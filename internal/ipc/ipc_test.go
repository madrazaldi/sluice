package ipc

import "testing"

func TestVerificationOK(t *testing.T) {
	for _, c := range []struct {
		exit, direct string
		want         bool
	}{
		{"192.0.2.1", "198.51.100.1", true},
		{"192.0.2.1", "192.0.2.1", false},
		{"192.0.2.1", "2001:db8::1", false}, // tells nothing
		{"2001:db8::2", "2001:db8::1", true},
		{"", "192.0.2.1", false},
	} {
		v := Verification{Exit: Address{IP: c.exit}, Direct: Address{IP: c.direct}}
		if v.OK() != c.want {
			t.Errorf("%q and %q: want %v", c.exit, c.direct, c.want)
		}
	}
}
