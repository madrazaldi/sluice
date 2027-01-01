package version

import "testing"

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v1.2.3", "1.2.2", true}, {"v1.10.0", "1.9.9", true}, {"v1.2.3", "1.2.3", false},
		{"v1.2.3", "1.3.0", false}, {"nightly", "1.0.0", false}, {"v2.0.0", "", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
