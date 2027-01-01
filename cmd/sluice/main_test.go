package main

import (
	"slices"
	"strings"
	"testing"
)

func TestWithProxyReplaces(t *testing.T) {
	got := withProxy([]string{"PATH=/bin", "http_proxy=http://old", "NO_PROXY=*", "Https_Proxy=http://old", "my_http_proxy=x"}, "u:p@127.0.0.1:1")
	for _, want := range []string{"PATH=/bin", "my_http_proxy=x", "http_proxy=http://u:p@127.0.0.1:1", "NO_PROXY=localhost,127.0.0.1,::1"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q is missing from %q", want, got)
		}
	}
	seen := map[string]bool{}
	for _, e := range got {
		k, v, _ := strings.Cut(e, "=")
		if seen[k] || v == "http://old" || v == "*" {
			t.Errorf("left over: %q", e)
		}
		seen[k] = true
	}
}
