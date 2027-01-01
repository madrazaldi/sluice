package tunnel

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

// Exit is a Mullvad server visible to sluice's node.
type Exit struct {
	ID          tailcfg.StableNodeID
	Name        string // e.g. "ch-zrh-wg-001"
	Country     string
	CountryCode string
	City        string
	CityCode    string
	Position    position
	Priority    int
	Online      bool
}

// position is a place in degrees.
type position struct{ lat, lon float64 }

// distance returns the approximate distance between two places in km.
func (p position) distance(q position) float64 {
	const radius = 6371
	rad := func(deg float64) float64 { return deg * math.Pi / 180 }
	sin2 := func(x float64) float64 { return math.Sin(x/2) * math.Sin(x/2) }
	h := sin2(rad(q.lat-p.lat)) + math.Cos(rad(p.lat))*math.Cos(rad(q.lat))*sin2(rad(q.lon-p.lon))
	return 2 * radius * math.Asin(math.Sqrt(min(h, 1)))
}

// Selection is the user's preferred location. Empty fields mean "any".
type Selection struct{ CountryCode, CityCode string }

func (s Selection) matches(e Exit) bool {
	return (s.CountryCode == "" || s.CountryCode == e.CountryCode) &&
		(s.CityCode == "" || s.CityCode == e.CityCode)
}

const mullvadSuffix = ".mullvad.ts.net."

// mullvadExits extracts the Mullvad servers from a status, in no useful order.
func mullvadExits(st *ipnstate.Status) []Exit {
	var out []Exit
	for _, p := range st.Peer {
		if !p.ExitNodeOption || p.Location == nil || !strings.HasSuffix(p.DNSName, mullvadSuffix) {
			continue
		}
		out = append(out, Exit{
			ID:          p.ID,
			Name:        strings.TrimSuffix(p.DNSName, mullvadSuffix),
			Country:     p.Location.Country,
			CountryCode: p.Location.CountryCode,
			City:        p.Location.City,
			CityCode:    p.Location.CityCode,
			Position:    position{p.Location.Latitude, p.Location.Longitude},
			Priority:    p.Location.Priority,
			Online:      p.Online,
		})
	}
	return out
}

// pick chooses the server to use. It keeps current while that still fits, then
// prefers the location nearest to home, if that is known, then the highest
// priority, choosing randomly among equals to spread load. Servers in avoid are
// used only if nothing else matches.
func pick(exits []Exit, sel Selection, current tailcfg.StableNodeID, home *position, avoid map[tailcfg.StableNodeID]bool) (Exit, bool) {
	var fit []Exit
	for _, e := range exits {
		if e.Online && sel.matches(e) {
			fit = append(fit, e)
		}
	}
	if len(fit) == 0 {
		return Exit{}, false
	}
	if fresh := slices.DeleteFunc(slices.Clone(fit), func(e Exit) bool { return avoid[e.ID] }); len(fresh) > 0 {
		fit = fresh
	}
	if i := slices.IndexFunc(fit, func(e Exit) bool { return e.ID == current }); i >= 0 {
		return fit[i], true
	}
	// Nearby data centers count as equally near.
	dist := func(e Exit) float64 {
		if home == nil {
			return 0
		}
		return math.Round(home.distance(e.Position) / 100)
	}
	rand.Shuffle(len(fit), func(i, j int) { fit[i], fit[j] = fit[j], fit[i] })
	return slices.MinFunc(fit, func(a, b Exit) int {
		return cmp.Or(cmp.Compare(dist(a), dist(b)), cmp.Compare(b.Priority, a.Priority))
	}), true
}

// Location is a country with its cities, for building menus.
type Location struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Cities []City `json:"cities"`
}

// City is a selectable city.
type City struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

func locations(exits []Exit) []Location {
	countries := map[string]*Location{}
	seen := map[[2]string]bool{}
	for _, e := range exits {
		if !e.Online {
			continue
		}
		c := countries[e.CountryCode]
		if c == nil {
			c = &Location{Code: e.CountryCode, Name: e.Country}
			countries[e.CountryCode] = c
		}
		if k := [2]string{e.CountryCode, e.CityCode}; !seen[k] {
			seen[k] = true
			c.Cities = append(c.Cities, City{e.CityCode, e.City})
		}
	}
	out := []Location{}
	for _, c := range countries {
		slices.SortFunc(c.Cities, func(a, b City) int { return cmp.Compare(a.Name, b.Name) })
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b Location) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
