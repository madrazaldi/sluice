// Package version knows which release this is.
package version

import (
	"runtime/debug"
	"strconv"
	"strings"
)

// release is set with -ldflags "-X" for released builds, like "1.2.3".
var release string

// String returns the version for people to read.
func String() string {
	if release != "" {
		return release
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return "development build " + s.Value[:7]
		}
	}
	return "development build"
}

// Release returns the version if this is a released build, or "".
func Release() string { return release }

// Newer reports whether version a comes after b. Both look like "v1.2.3";
// anything after that is ignored. It is false if either is malformed.
func Newer(a, b string) bool {
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func parse(s string) (out [3]int, ok bool) {
	s, _, _ = strings.Cut(strings.TrimPrefix(s, "v"), "-")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
