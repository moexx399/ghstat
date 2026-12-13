package main

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestPlanRerun(t *testing.T) {
	for _, tc := range []struct {
		c        Check
		desc     string
		path     string
		errMatch string
	}{
		{Check{Name: "build", Conclusion: "failure", RunID: 2}, "re-run the failed jobs of build", "/repos/acme/api/actions/runs/2/rerun-failed-jobs", ""},
		{Check{Name: "build", Conclusion: "cancelled", RunID: 2}, "re-run all of build", "/repos/acme/api/actions/runs/2/rerun", ""},
		{Check{Name: "test", Conclusion: "failure", RunID: 77, JobID: 88}, "re-run job test", "/repos/acme/api/actions/jobs/88/rerun", ""},
		{Check{Name: "lint", Status: "in_progress", RunID: 3}, "", "", "still running"},
		{Check{Name: "sonar", Conclusion: "failure"}, "", "", "isn't a GitHub Actions check"},
	} {
		p, err := planRerun("acme/api", tc.c)
		switch {
		case tc.errMatch != "":
			if err == nil || !strings.Contains(err.Error(), tc.errMatch) {
				t.Errorf("%s: err %v, want %q", tc.c.Name, err, tc.errMatch)
			}
		case err != nil || p.desc != tc.desc || len(p.paths) != 1 || p.paths[0] != tc.path:
			t.Errorf("%s: %+v %v", tc.c.Name, p, err)
		}
	}

	s := RepoStatus{Repo: Repo{Name: "acme/api"}, Checks: []Check{
		{Name: "build", Source: SourceActions, Conclusion: "failure", RunID: 2},
		{Name: "build / unit", Source: SourceCommit, Conclusion: "failure", RunID: 2, JobID: 9}, // same run
		{Name: "deploy", Source: SourceActions, Conclusion: "timed_out", RunID: 5},
		{Name: "lint", Source: SourceActions, Conclusion: "success", RunID: 6},
		{Name: "sonar", Source: SourceCommit, Conclusion: "failure"},
	}}
	p, err := planRerunFailed(s)
	if err != nil || p.desc != "re-run the failed jobs of build, deploy in api" || strings.Join(p.paths, " ") != "/repos/acme/api/actions/runs/2/rerun-failed-jobs /repos/acme/api/actions/runs/5/rerun-failed-jobs" {
		t.Fatalf("repo plan %+v %v", p, err)
	}
	if _, err := planRerunFailed(RepoStatus{Repo: Repo{Name: "acme/ok"}}); err == nil {
		t.Fatal("nothing to re-run should be an error")
	}
}

// R asks first, then sends the re-run and refreshes.
func TestTUIRerun(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	repos := []Repo{{Name: "acme/api"}}
	m := newModel(gh, repos, 0)
	m.width, m.height = 120, 40
	m = update(t, m, statusesMsg{gh.fetchAll(context.Background(), repos), time.Now()})

	press := func(k string) tea.Cmd {
		t.Helper()
		next, cmd := m.key(k)
		m = next.(model)
		return cmd
	}
	// On the repo: every failed Actions run. n cancels.
	press("R")
	if m.confirm == nil || !strings.Contains(m.View(), "Re-run the failed jobs of build in api? y/n") {
		t.Fatalf("no confirmation:\n%s", m.View())
	}
	if press("n"); m.confirm != nil || m.note != "Cancelled" {
		t.Fatalf("n should cancel: %+v", m.confirm)
	}
	press("R")
	cmd := press("y")
	if cmd == nil {
		t.Fatal("y sent nothing")
	}
	msg := cmd()
	if got := <-reruns; got != "runs/2/rerun-failed-jobs" {
		t.Fatalf("re-ran %s", got)
	}
	m = update(t, m, msg)
	if m.err != nil || !strings.Contains(m.View(), "Requested: re-run the failed jobs of build in api") {
		t.Fatalf("after re-run: %v\n%s", m.err, m.View())
	}

	// On a check: that one job. Checks are build, lint, nightly, sonar, test.
	press("tab")
	press("j") // lint: still running
	if press("R"); m.err == nil || !strings.Contains(m.err.Error(), "still running") || m.confirm != nil {
		t.Fatalf("running check: %v", m.err)
	}
	press("G") // test
	press("R")
	if msg := press("enter")(); msg.(rerunMsg).err != nil {
		t.Fatal(msg.(rerunMsg).err)
	}
	if got := <-reruns; got != "jobs/88/rerun" {
		t.Fatalf("re-ran %s", got)
	}
}

func update(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, _ := m.Update(msg)
	return next.(model)
}
