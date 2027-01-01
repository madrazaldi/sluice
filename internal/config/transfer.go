package config

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/madrazaldi/sluice/internal/rules"
)

// file is what Export writes.
type file struct {
	Version  int       `json:"version"`
	Profiles []Profile `json:"profiles"`
}

// Export returns all profiles, without other settings, for ParseImport.
func (c *Config) Export() []byte {
	f := file{Version: 1}
	for _, p := range append([]Profile{c.Profile}, c.Profiles...) {
		p.Name = p.Title()
		f.Profiles = append(f.Profiles, p)
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		panic(err) // strings only
	}
	return append(b, '\n')
}

// ParseImport reads either what Export wrote, or a plain list of sites.
func ParseImport(text string) ([]Profile, rules.List, error) {
	if !strings.HasPrefix(strings.TrimSpace(text), "{") {
		l, err := rules.ParseSites(text)
		return nil, l, err
	}
	var f file
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		return nil, nil, err
	}
	if f.Version != 1 || len(f.Profiles) == 0 {
		return nil, nil, errors.New("this is not an export of sluice's rules, or from a newer version")
	}
	return f.Profiles, nil, nil
}

// Import adds profiles. They replace those with the same names.
func (c *Config) Import(list []Profile) error {
	for _, p := range list {
		p = p.clone()
		if p.Name == "" {
			p.Name = DefaultProfile
		}
		if err := checkProfileName(p.Name); err != nil {
			return err
		}
		if p.Name == c.Title() {
			c.Profile = p
		} else if i := c.profile(p.Name); i >= 0 {
			c.Profiles[i] = p
		} else {
			c.Profiles = append(c.Profiles, p)
		}
	}
	return nil
}
