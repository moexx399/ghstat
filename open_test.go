package main

import (
	"slices"
	"testing"
)

func TestOpenCommand(t *testing.T) {
	const u = "https://github.com/acme/api/actions?query=branch%3Amain&x=1"
	for _, tc := range []struct {
		goos, name string
		args       []string
	}{
		{"linux", "xdg-open", []string{u}},
		{"freebsd", "xdg-open", []string{u}},
		{"darwin", "open", []string{u}},
		{"windows", "rundll32", []string{"url.dll,FileProtocolHandler", u}},
	} {
		name, args := openCommand(tc.goos, u)
		if name != tc.name || !slices.Equal(args, tc.args) {
			t.Errorf("%s: %s %q, want %s %q", tc.goos, name, args, tc.name, tc.args)
		}
	}
}
