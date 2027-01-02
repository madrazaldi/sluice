package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Rule selects traffic by site, by app, or a site in one app.
type Rule struct {
	Site string `json:"site,omitempty"` // see [NormalizeSite]
	App  string `json:"app,omitempty"`  // see [NormalizeApp]
	// Except makes matching traffic count as not listed.
	Except bool `json:"except,omitempty"`
	// Off keeps the rule without applying it.
	Off   bool   `json:"off,omitempty"`
	Note  string `json:"note,omitempty"`
	Group string `json:"group,omitempty"`
}

// List is the user's selection of sites and apps.
type List []Rule

// UnmarshalJSON also accepts the format of sluice 0.1, which had one list of
// sites and one of apps.
func (l *List) UnmarshalJSON(b []byte) error {
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return json.Unmarshal(b, (*[]Rule)(l))
	}
	var old struct{ Sites, Apps []string }
	if err := json.Unmarshal(b, &old); err != nil {
		return err
	}
	*l = List{}
	for _, s := range old.Sites {
		*l = append(*l, Rule{Site: s})
	}
	for _, a := range old.Apps {
		*l = append(*l, Rule{App: a})
	}
	return nil
}

// Same reports whether both rules select the same traffic. A list has at most
// one of them.
func (r Rule) Same(o Rule) bool { return r.Site == o.Site && r.App == o.App }

// String returns the rule the way [ParseRule] reads it.
func (r Rule) String() string {
	s := r.Site
	if r.App != "" {
		s = strings.TrimSpace(s + " @" + r.App)
	}
	if r.Except {
		s = "!" + s
	}
	return s
}

// Title describes what the rule selects.
func (r Rule) Title() string {
	switch {
	case r.Site == "":
		return AppName(r.App)
	case r.App == "":
		return r.Site
	}
	return r.Site + " in " + AppName(r.App)
}

// AppName shortens an app rule or path to the name of the program.
func AppName(p string) string { return strings.TrimSuffix(path.Base(p), ".app") }

// ParseRule reads "SITE", "@APP" or "SITE @APP", each optionally after a "!",
// which makes it an exception.
func ParseRule(text string) (Rule, error) {
	var r Rule
	s := strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(s, "!"); ok {
		r.Except, s = true, strings.TrimSpace(rest)
	}
	if rest, ok := strings.CutPrefix(s, "@"); ok {
		r.App = rest
	} else if site, app, ok := strings.Cut(s, " @"); ok {
		r.Site, r.App = site, app
	} else {
		r.Site = s
	}
	return r.Normalize()
}

// beforeApp matches where the app of a rule starts, up to its "@". Paths of apps
// may contain any kind of space themselves.
var beforeApp = regexp.MustCompile(`(^!?|^[\s\v\x{85}\pZ]+!|[\s\v\x{85}\pZ])@`)

// ParseSites reads any number of sites separated by spaces, commas, semicolons
// or newlines. Other rules must be separated by commas, semicolons or newlines.
// "#" starts a comment. Either all rules are valid or none is returned.
func ParseSites(text string) (List, error) {
	var out List
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		for _, part := range strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ';' }) {
			fields := strings.Fields(part)
			if m := beforeApp.FindStringIndex(part); m != nil { // "SITE @APP" is one rule
				fields = []string{strings.TrimSpace(part[:m[1]-1]) + " " + part[m[1]-1:]}
			}
			for _, f := range fields {
				r, err := ParseRule(f)
				if err != nil {
					return nil, err
				}
				out = out.Add(r)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("empty rule")
	}
	return out, nil
}

// Normalize validates the rule and returns its canonical form.
func (r Rule) Normalize() (Rule, error) {
	if strings.TrimSpace(r.Site) == "" && strings.TrimSpace(r.App) == "" {
		return r, errors.New("empty rule")
	}
	var err error
	if r.Site != "" {
		// An exception for "www.example.com" must not grow to the whole site.
		if r.Site, err = normalizeSite(r.Site, r.Except); err != nil {
			return r, err
		}
	}
	if r.App != "" {
		if r.App, err = NormalizeApp(r.App); err != nil {
			return r, err
		}
	}
	for _, f := range []*string{&r.Note, &r.Group} {
		*f = strings.TrimSpace(*f)
		if len(*f) > 200 || strings.ContainsFunc(*f, unicode.IsControl) {
			return r, fmt.Errorf("%q is not a valid note or group", *f)
		}
	}
	return r, nil
}

// Index returns the position of the rule that selects the same traffic, or -1.
func (l List) Index(r Rule) int { return slices.IndexFunc(l, r.Same) }

// Add returns the list with r, which replaces a rule for the same traffic.
func (l List) Add(r Rule) List {
	if i := l.Index(r); i >= 0 {
		l = slices.Clone(l)
		l[i] = r
		return l
	}
	return append(slices.Clone(l), r)
}

// Normalize returns the canonical form of all rules, without duplicates.
func (l List) Normalize() (List, error) {
	out := List{}
	for _, r := range l {
		n, err := r.Normalize()
		if err != nil {
			return nil, err
		}
		if out.Index(n) < 0 {
			out = append(out, n)
		}
	}
	return out, nil
}

// Groups returns the names of the list's groups, sorted. Case does not matter.
func (l List) Groups() (out []string) {
	for _, r := range l {
		if r.Group != "" && !slices.ContainsFunc(out, func(g string) bool { return strings.EqualFold(g, r.Group) }) {
			out = append(out, r.Group)
		}
	}
	slices.Sort(out)
	return out
}

// Hint explains why a rule does nothing, or contradicts another one. It returns
// "" if there is nothing to say.
func (l List) Hint(r Rule) string {
	if r.Off {
		return ""
	}
	rest := slices.DeleteFunc(slices.Clone(l), func(o Rule) bool { return o.Off || o.Same(r) })
	if r.Site == "" {
		for _, o := range rest {
			if o.Site == "" && o.Except != r.Except && o.App != r.App && appsOverlap(o.App, r.App) {
				return "contradicts " + o.App + "; the exception wins"
			}
		}
	}
	if r.App != "" {
		if r.Except && !slices.ContainsFunc(rest, func(o Rule) bool { return !o.Except }) {
			return "has no effect: nothing else is listed"
		}
		return ""
	}
	// What would decide without this rule?
	for _, o := range rest {
		if o.App != "" && !o.Except {
			return "" // depends on the app
		}
	}
	// Only rules that cover all of r matter. Compiling no others also keeps
	// this fast for long lists.
	s, err := Compile(Exclude, slices.DeleteFunc(rest, func(o Rule) bool { return o.App != "" || !covers(o.Site, r.Site) }))
	if err != nil {
		return ""
	}
	d := s.Decide(r.probe(), nil)
	switch {
	case r.Except && !d.Bypass:
		return "has no effect: nothing else covers this site"
	case !r.Except && d.Bypass && d.Rule != nil && d.Rule.App == "" && !l.between(r, *d.Rule):
		return "already covered by " + d.Rule.Site
	}
	return ""
}

// between reports whether an exception lies between r and the wider rule w, or
// inside r, so that removing r would change something.
func (l List) between(r, w Rule) bool {
	return slices.ContainsFunc(l, func(o Rule) bool { return o.Except && !o.Off && !o.Same(r) && !o.Same(w) && o.Site != "" })
}

// covers reports whether the site rule w matches everything that s does.
func covers(w, s string) bool {
	a, isNet := parseNet(w)
	b, isNet2 := parseNet(s)
	if isNet || isNet2 {
		return isNet && isNet2 && a.Bits() <= b.Bits() && a.Contains(b.Addr())
	}
	if strings.HasPrefix(w, "=") {
		return w == s
	}
	name, below := strings.CutPrefix(s, "*.")
	name = strings.TrimPrefix(name, "=")
	if base, ok := strings.CutPrefix(w, "*."); ok {
		return strings.HasSuffix(name, "."+base) || (below && name == base)
	}
	return name == w || strings.HasSuffix(name, "."+w)
}

// probe returns a host that the rule's site matches.
func (r Rule) probe() string {
	if n, ok := parseNet(r.Site); ok {
		return n.Addr().String()
	}
	if s, ok := strings.CutPrefix(r.Site, "*."); ok {
		return "x." + s
	}
	return strings.TrimPrefix(r.Site, "=")
}

func appsOverlap(a, b string) bool {
	return MatchApp(a, App{Paths: []string{b}}) || MatchApp(b, App{Paths: []string{a}})
}
