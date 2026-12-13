package main

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestJobLog(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	want := []string{
		"##[group]Run go test ./...",
		"go test ./...",
		"--- FAIL: TestThing check.go:1", // no timestamp, colour or tab
		"##[error]Process completed with exit code 1.",
	} // not the set-up before it or the clean-up after
	for _, c := range []Check{
		{Name: "unit", Source: SourceCommit, Conclusion: "failure", RunID: 2, JobID: 88}, // the check run's own job
		{Name: "build", Source: SourceActions, Conclusion: "failure", RunID: 2},          // the run's failed job
	} {
		l, err := gh.jobLog(context.Background(), "acme/api", c)
		if err != nil {
			t.Fatal(err)
		}
		if l.Job != "unit" || l.Step != "Run tests" || l.State != stateFailed || l.URL == "" || l.Note != "" {
			t.Fatalf("%s: %+v", c.Name, l)
		}
		if strings.Join(l.Lines, "|") != strings.Join(want, "|") {
			t.Fatalf("%s lines:\n%q\nwant\n%q", c.Name, l.Lines, want)
		}
	}
	if _, err := gh.jobLog(context.Background(), "acme/api", Check{Name: "sonar"}); err == nil || !strings.Contains(err.Error(), "isn't a GitHub Actions check") {
		t.Fatalf("external check: %v", err)
	}
}

func TestStepLines(t *testing.T) {
	at := func(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }
	p := func(t time.Time) *time.Time { return &t }
	// As in a real log: the previous step ends and the next begins in the
	// same seconds as the failed step.
	lines := parseLog("2026-01-01T00:00:01.5Z before\n" +
		"2026-01-01T00:00:02.1Z end of the step before\n" +
		"2026-01-01T00:00:02.2Z ##[group]Run make\n" +
		"continued\n" + // shares the line above's time
		"2026-01-01T00:00:03.1Z ##[error]bad thing\n" +
		"2026-01-01T00:00:03.8Z ##[error]Process completed with exit code 2.\n" +
		"2026-01-01T00:00:03.9Z Post job cleanup.\n" +
		"2026-01-01T00:00:04.1Z after\n")
	step := &jobStep{StartedAt: p(at("2026-01-01T00:00:02Z")), CompletedAt: p(at("2026-01-01T00:00:03Z"))}
	text := func(ls []logLine) string {
		var s []string
		for _, l := range ls {
			s = append(s, l.text)
		}
		return strings.Join(s, "|")
	}
	if got := text(stepLines(lines, step)); got != "##[group]Run make|continued|##[error]bad thing|##[error]Process completed with exit code 2." {
		t.Fatalf("got %q", got)
	}
	if got := stepLines(lines, nil); len(got) != 8 {
		t.Fatalf("no failed step: %d lines", len(got))
	}
	later := &jobStep{StartedAt: p(at("2026-01-02T00:00:00Z")), CompletedAt: p(at("2026-01-02T00:00:01Z"))}
	if got := stepLines(lines, later); len(got) != 8 {
		t.Fatalf("step outside the log: %d lines", len(got))
	}
}

func TestParseLog(t *testing.T) {
	var got []string
	for _, l := range parseLog("\ufeff2026-01-01T00:00:00.1234567Z \x1b[1;31mred\x1b[0m\x07 bell\r\nno timestamp\n") {
		got = append(got, l.text)
	}
	if strings.Join(got, "|") != "red bell|no timestamp" {
		t.Fatalf("%q", got)
	}
}

// enter on a check opens its log; esc closes it.
func TestTUILog(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	repos := []Repo{{Name: "acme/api"}}
	m := newModel(gh, repos, 0)
	m.width, m.height = 100, 30
	m = update(t, m, statusesMsg{gh.fetchAll(context.Background(), repos), time.Now()})
	press := func(k string) tea.Cmd {
		t.Helper()
		next, cmd := m.key(k)
		m = next.(model)
		return cmd
	}
	press("enter") // into the checks
	cmd := press("enter")
	if m.log == nil || !m.log.loading || !strings.Contains(m.View(), "Reading the log") {
		t.Fatalf("log not opening:\n%s", m.View())
	}
	m = update(t, m, findMsg[logMsg](t, cmd))
	view := m.View()
	for _, s := range []string{"build › unit · log", "failed at: Run tests", "--- FAIL: TestThing", "Process completed with exit code 1.", "esc back"} {
		if !strings.Contains(view, s) {
			t.Errorf("log view lacks %q:\n%s", s, view)
		}
	}
	if press("esc"); m.log != nil || !strings.Contains(m.View(), "enter log") {
		t.Fatalf("esc should close the log:\n%s", m.View())
	}
}

// findMsg runs cmd, and the commands of any batch it returns, until one
// produces a T.
func findMsg[T tea.Msg](t *testing.T, cmd tea.Cmd) T {
	t.Helper()
	cmds := []tea.Cmd{cmd}
	for len(cmds) > 0 {
		c := cmds[0]
		cmds = cmds[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case T:
			return msg
		case tea.BatchMsg:
			cmds = append(cmds, msg...)
		}
	}
	var zero T
	t.Fatalf("no %T", zero)
	return zero
}
