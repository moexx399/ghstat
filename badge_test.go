package main

import (
	"path/filepath"
	"testing"
)

func TestBadgeName(t *testing.T) {
	dir := t.TempDir()
	def := filepath.Join(dir, "repos.conf")
	t.Setenv("GHSTAT_CONFIG", def)

	// The default file and branches keep the plain names existing setups use.
	if got := badgeName("ci", "", def, ""); got != "ci" {
		t.Fatalf("default ci badge %q", got)
	}
	if got := badgeName("prs", "7d", def, ""); got != "prs-7d" {
		t.Fatalf("default prs badge %q", got)
	}
	// The same file named relatively is still the default.
	t.Chdir(dir)
	if got := badgeName("ci", "", "repos.conf", ""); got != "ci" {
		t.Fatalf("relative default %q", got)
	}

	// Other files and branches get caches of their own, stable across runs.
	work := filepath.Join(dir, "work.conf")
	names := map[string]bool{}
	for _, n := range []string{
		badgeName("ci", "", def, ""),
		badgeName("ci", "", work, ""),
		badgeName("ci", "", def, "release"),
		badgeName("ci", "", work, "release"),
		badgeName("prs", "7d", work, ""),
		badgeName("prs", "", work, ""),
	} {
		if names[n] {
			t.Fatalf("badge name %q used twice", n)
		}
		names[n] = true
	}
	if a, b := badgeName("ci", "", work, ""), badgeName("ci", "", "work.conf", ""); a != b {
		t.Fatalf("same file, different names: %q %q", a, b)
	}
}
