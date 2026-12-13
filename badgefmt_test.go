package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBadgeFormats(t *testing.T) {
	failing := badgeData{Kind: "ci", Failed: 2, Running: 1, Passed: 5, Unreachable: 1}
	ok := badgeData{Kind: "ci", Passed: 7}
	prs := badgeData{Kind: "prs", Open: 3}
	setup := badgeData{Kind: "prs", Setup: true}
	for _, tc := range []struct {
		d      badgeData
		format string
		want   string
	}{
		{failing, "tmux", "#[fg=#6c7086]GH #[fg=#f38ba8]✗ 2 #[fg=#f9e2af]⟳ 1 #[fg=#9399b2]⚠ 1 #[fg=#a6e3a1]✓ 5#[fg=default]"},
		{failing, "plain", "GH ✗ 2 ⟳ 1 ⚠ 1 ✓ 5"},
		{ok, "plain", "GH ✓ ok"},
		{prs, "plain", "PR 3"},
		{setup, "plain", "PR ⚠ setup"},
		{setup, "tmux", "#[fg=#6c7086]PR #[fg=#f38ba8]⚠ setup#[fg=default]"},
		{failing, "starship", "GH ✗ 2 ⟳ 1 ⚠ 1 ✓ 5"},
		{ok, "starship", ""}, // quiet when nothing needs attention
		{badgeData{Kind: "prs"}, "starship", ""},
		{prs, "starship", "PR 3"},
		{failing, "sketchybar", "label=✗ 2 ⟳ 1 ⚠ 1 ✓ 5\nlabel.color=0xfff38ba8\nicon=GH"},
		{ok, "sketchybar", "label=✓ ok\nlabel.color=0xffa6e3a1\nicon=GH"},
		{prs, "sketchybar", "label=3\nlabel.color=0xff89b4fa\nicon=PR"},
	} {
		if got := tc.d.render(tc.format); got != tc.want {
			t.Errorf("%+v %s:\n got %q\nwant %q", tc.d, tc.format, got, tc.want)
		}
	}

	var wb map[string]string
	if err := json.Unmarshal([]byte(failing.render("waybar")), &wb); err != nil {
		t.Fatal(err)
	}
	if wb["text"] != "GH ✗ 2 ⟳ 1 ⚠ 1 ✓ 5" || wb["class"] != "failed" || wb["alt"] != "failed" || wb["tooltip"] != "ghstat: 2 failing, 1 running, 5 passing, 1 repo unreachable" {
		t.Fatalf("waybar %v", wb)
	}
	var js map[string]any
	if err := json.Unmarshal([]byte(prs.render("json")), &js); err != nil {
		t.Fatal(err)
	}
	if js["kind"] != "prs" || js["open"] != 3.0 || js["state"] != "open" || js["text"] != "PR 3" {
		t.Fatalf("json %v", js)
	}
	for d, want := range map[*badgeData]string{&ok: "ok", &failing: "failed", {Kind: "ci", Running: 1}: "running", {Kind: "ci", Unreachable: 1}: "unreachable", &setup: "setup", {Kind: "prs"}: "none"} {
		if got := d.state(); got != want {
			t.Errorf("%+v: state %q, want %q", *d, got, want)
		}
	}
}

// A badge prints its cache in whichever format is asked for.
func TestBadgeRunFormats(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	t.Setenv("HOME", t.TempDir())
	conf := filepath.Join(t.TempDir(), "repos.conf")
	os.WriteFile(conf, []byte("acme/api\n"), 0o644)
	b := badgeJob{kind: "ci", config: conf}
	cache, err := newBadgeCache(badgeName("ci", "", conf, ""), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(badgeData{Kind: "ci", Failed: 1, Passed: 2})
	if err := cache.write(string(data)); err != nil {
		t.Fatal(err)
	}
	for format, want := range map[string]string{"tmux": "#[fg=#6c7086]GH #[fg=#f38ba8]✗ 1 #[fg=#a6e3a1]✓ 2#[fg=default]", "plain": "GH ✗ 1 ✓ 2"} {
		var out strings.Builder
		if err := b.run(t.Context(), &out, time.Hour, false, format); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("%s: %q, want %q", format, out.String(), want)
		}
	}
	var out, errOut strings.Builder
	if err := run([]string{"badge", "--format", "html", "--config", conf}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "invalid --format") {
		t.Fatalf("bad format: %v", err)
	}
}
