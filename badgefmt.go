package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// badgeFormats are the --format values of `ghstat badge`.
var badgeFormats = []string{"tmux", "plain", "json", "starship", "waybar", "sketchybar"}

// badgeData is what a badge shows, cached as JSON so each output format can
// be rendered from the same cache.
type badgeData struct {
	Kind        string `json:"kind"` // ci or prs
	Failed      int    `json:"failed"`
	Running     int    `json:"running"`
	Passed      int    `json:"passed"`
	Unreachable int    `json:"unreachable"` // repos that could not be read
	Open        int    `json:"open"`        // open PRs
	Setup       bool   `json:"setup"`       // no repos file or token
}

func ciBadge(statuses []RepoStatus) badgeData {
	var c Counts
	d := badgeData{Kind: "ci"}
	for _, s := range statuses {
		if len(s.Checks) == 0 && len(s.Errors) > 0 {
			d.Unreachable++
		}
		for _, ch := range s.Checks {
			c.add(ch.State())
		}
	}
	d.Failed, d.Running, d.Passed = c.Failed, c.Running, c.Passed
	return d
}

func prBadge(counts []PRCount) badgeData {
	d := badgeData{Kind: "prs"}
	for _, c := range counts {
		d.Open += c.Open
		if c.Err != "" {
			d.Unreachable++
		}
	}
	return d
}

// state is failed, running, unreachable, setup or ok (for CI); open, none,
// unreachable or setup (for PRs). It is the waybar class and the JSON state.
func (d badgeData) state() string {
	switch {
	case d.Setup:
		return "setup"
	case d.Kind == "prs" && d.Open > 0:
		return "open"
	case d.Kind == "prs" && d.Unreachable > 0:
		return "unreachable"
	case d.Kind == "prs":
		return "none"
	case d.Failed > 0:
		return "failed"
	case d.Running > 0:
		return "running"
	case d.Unreachable > 0:
		return "unreachable"
	}
	return "ok"
}

// color is the badge's main colour, by state.
func (d badgeData) color() string {
	return map[string]string{"failed": hexRed, "running": hexYellow, "unreachable": hexGray, "setup": hexRed,
		"ok": hexGreen, "open": hexBlue, "none": hexMuted}[d.state()]
}

// segment is one coloured part of a badge.
type segment struct{ color, text string }

// segments are the badge's parts after its label, e.g. "✗ 2", "✓ 5".
func (d badgeData) segments() []segment {
	switch {
	case d.Setup:
		return []segment{{hexRed, "⚠ setup"}}
	case d.Kind == "prs":
		segs := []segment{{d.color(), fmt.Sprint(d.Open)}}
		if d.Unreachable > 0 {
			segs = append(segs, segment{hexGray, fmt.Sprintf("⚠ %d", d.Unreachable)})
		}
		return segs
	case d.Failed == 0 && d.Running == 0 && d.Unreachable == 0:
		return []segment{{hexGreen, "✓ ok"}}
	}
	var segs []segment
	if d.Failed > 0 {
		segs = append(segs, segment{hexRed, fmt.Sprintf("✗ %d", d.Failed)})
	}
	if d.Running > 0 {
		segs = append(segs, segment{hexYellow, fmt.Sprintf("⟳ %d", d.Running)})
	}
	if d.Unreachable > 0 {
		segs = append(segs, segment{hexGray, fmt.Sprintf("⚠ %d", d.Unreachable)})
	}
	return append(segs, segment{hexGreen, fmt.Sprintf("✓ %d", d.Passed)})
}

func (d badgeData) label() string { return map[string]string{"ci": "GH", "prs": "PR"}[d.Kind] }

// plain is the badge without colours, e.g. "GH ✗ 2 ✓ 5".
func (d badgeData) plain() string {
	parts := []string{d.label()}
	for _, s := range d.segments() {
		parts = append(parts, s.text)
	}
	return strings.Join(parts, " ")
}

// tooltip spells the badge out, for waybar.
func (d badgeData) tooltip() string {
	if d.Setup {
		return "ghstat: no repos file or GitHub token"
	}
	var parts []string
	if d.Kind == "prs" {
		parts = append(parts, fmt.Sprintf("%d open pull requests", d.Open))
	} else {
		parts = append(parts, fmt.Sprintf("%d failing", d.Failed), fmt.Sprintf("%d running", d.Running), fmt.Sprintf("%d passing", d.Passed))
	}
	if d.Unreachable == 1 {
		parts = append(parts, "1 repo unreachable")
	} else if d.Unreachable > 1 {
		parts = append(parts, fmt.Sprintf("%d repos unreachable", d.Unreachable))
	}
	return "ghstat: " + strings.Join(parts, ", ")
}

// render is the badge in format.
func (d badgeData) render(format string) string {
	switch format {
	case "plain":
		return d.plain()
	case "json":
		b, _ := json.Marshal(struct {
			badgeData
			State string `json:"state"`
			Text  string `json:"text"`
		}{d, d.state(), d.plain()})
		return string(b)
	case "starship":
		// Nothing when nothing needs attention, so the prompt stays quiet;
		// colour it with the module's style.
		if s := d.state(); s == "ok" || s == "none" {
			return ""
		}
		return d.plain()
	case "waybar":
		b, _ := json.Marshal(map[string]string{"text": d.plain(), "tooltip": d.tooltip(), "class": d.state(), "alt": d.state()})
		return string(b)
	case "sketchybar":
		// One `sketchybar --set` argument per line; see the README.
		return "label=" + strings.TrimPrefix(d.plain(), d.label()+" ") + "\n" +
			"label.color=0xff" + strings.TrimPrefix(d.color(), "#") + "\n" +
			"icon=" + d.label()
	}
	out := "#[fg=" + hexMuted + "]" + d.label()
	for _, s := range d.segments() {
		out += " #[fg=" + s.color + "]" + s.text
	}
	return out + "#[fg=default]"
}
