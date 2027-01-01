package presets

import "testing"

func TestPresets(t *testing.T) {
	names := map[string]bool{}
	for _, p := range All {
		if names[p.Name] || p.Category == "" || len(p.Sites) == 0 {
			t.Errorf("%+v: duplicate or incomplete", p)
		}
		names[p.Name] = true
		got, err := p.Rules().Normalize()
		if err != nil || len(got) != len(p.Sites) {
			t.Errorf("%s: %v, %v", p.Name, got, err)
		}
		for i, r := range got {
			if r.Site != p.Sites[i] || r.Group != p.Name {
				t.Errorf("%s: %q is not in canonical form", p.Name, p.Sites[i])
			}
		}
	}
	if p, ok := Find("netflix"); !ok || p.Name != "Netflix" {
		t.Error("Find must ignore case")
	}
}
