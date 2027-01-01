// Package apps lists the installed programs, so that they can be picked as app
// rules before they run.
package apps

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

// App is an installed program with a user interface.
type App struct {
	Name string   `json:"name"`
	Rule string   `json:"rule"`           // the app rule that matches it
	Icon string   `json:"icon,omitempty"` // a PNG or ICNS file
	Exec []string `json:"exec,omitempty"` // starts it
}

var cache struct {
	sync.Mutex
	list []App
	at   time.Time
}

// Installed returns the installed programs, sorted by name.
func Installed() []App {
	cache.Lock()
	defer cache.Unlock()
	if time.Since(cache.at) > time.Minute {
		cache.list, cache.at = tidy(installed()), time.Now()
	}
	return slices.Clone(cache.list)
}

func tidy(list []App) (out []App) {
	seen := map[string]bool{}
	for _, a := range list {
		if a.Name != "" && a.Rule != "" && !seen[a.Rule] {
			seen[a.Rule] = true
			out = append(out, a)
		}
	}
	slices.SortStableFunc(out, func(a, b App) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

// Find returns the installed program that an app rule or an executable stands
// for.
func Find(list []App, rule string) (App, bool) {
	for _, a := range list {
		if a.Rule == rule {
			return a, true
		}
	}
	for _, a := range list {
		if rules.MatchApp(a.Rule, rules.App{Paths: []string{rule}}) || rules.MatchApp(rule, rules.App{Paths: []string{a.Rule}}) {
			return a, true
		}
	}
	return App{}, false
}
