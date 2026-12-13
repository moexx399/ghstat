package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNotifyCommand(t *testing.T) {
	const title, body = `ghstat: 1 "failed"`, "✗ api: build; rm -rf / $(x) `y`"
	mac, _ := notifyCommand("darwin", title, body)
	if mac.Args[0] != "osascript" || !slices.Equal(mac.Args[len(mac.Args)-2:], []string{title, body}) || strings.Contains(strings.Join(mac.Args[:len(mac.Args)-2], " "), "rm -rf") {
		t.Fatalf("darwin: %q", mac.Args)
	}
	win, _ := notifyCommand("windows", title, body)
	if win.Args[0] != "powershell" || strings.Contains(strings.Join(win.Args, " "), "rm -rf") ||
		!slices.Contains(win.Env, "GHSTAT_TITLE="+title) || !slices.Contains(win.Env, "GHSTAT_BODY="+body) {
		t.Fatalf("windows: %q", win.Args)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin) // no notify-send
	if _, err := notifyCommand("linux", title, body); err == nil || !strings.Contains(err.Error(), "notify-send not found") {
		t.Fatalf("linux without notify-send: %v", err)
	}
	if runtime.GOOS != "windows" {
		// A stand-in notify-send that records its arguments.
		args := filepath.Join(t.TempDir(), "args")
		os.WriteFile(filepath.Join(bin, "notify-send"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+args+"\n"), 0o755)
		cmd, err := notifyCommand("linux", title, body)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(args)
		if string(got) != "--app-name=ghstat\n"+title+"\n"+body+"\n" {
			t.Fatalf("notify-send got %q", got)
		}
	}
}

func TestChanges(t *testing.T) {
	repo := func(checks ...Check) []RepoStatus {
		return []RepoStatus{{Repo: Repo{Name: "acme/api"}, Branch: "main", DefaultBranch: true, Checks: checks}}
	}
	run := func(name, status, conclusion, url string) Check {
		return Check{Name: name, Source: SourceActions, Status: status, Conclusion: conclusion, URL: url}
	}
	prev := repo(run("build", "in_progress", "", "r1"), run("lint", "completed", "failure", "r2"), run("test", "completed", "success", "r3"), run("deploy", "in_progress", "", "r4"))
	next := repo(
		run("build", "completed", "failure", "r1"),   // running → failed
		run("lint", "completed", "success", "r5"),    // failed → passed
		run("test", "completed", "success", "r6"),    // passed again: not news
		run("deploy", "in_progress", "", "r4"),       // still running
		run("release", "completed", "failure", "r7"), // new: not watched
	)
	var got []string
	for _, c := range changes(prev, next) {
		got = append(got, c.repo+":"+c.check.Name+":"+c.from.String()+">"+c.check.State().String())
	}
	if strings.Join(got, " ") != "api:build:running>failed api:lint:failed>passed" {
		t.Fatalf("got %v", got)
	}
	// A re-run that failed again is news; the same failed run is not.
	again := changes(repo(run("build", "completed", "failure", "r1")), repo(run("build", "completed", "failure", "r8")))
	same := changes(repo(run("build", "completed", "failure", "r1")), repo(run("build", "completed", "failure", "r1")))
	if len(again) != 1 || len(same) != 0 {
		t.Fatalf("failed again %d, same %d", len(again), len(same))
	}
	if len(changes(nil, next)) != 0 {
		t.Fatal("first fetch should not notify")
	}

	title, body := changeNotice(changes(prev, next))
	if title != "ghstat: 1 failed, 1 passed" || body != "✗ api: build\n✓ api: lint" {
		t.Fatalf("notice %q %q", title, body)
	}
	var many []change
	for range 8 {
		many = append(many, change{"api", run("x", "completed", "failure", ""), stateRunning})
	}
	if _, body := changeNotice(many); strings.Count(body, "\n") != 5 || !strings.HasSuffix(body, "and 3 more") {
		t.Fatalf("long notice %q", body)
	}
}

// The TUI notifies of checks that change between refreshes, and says once
// if notifications don't work.
func TestTUINotify(t *testing.T) {
	var sent []string
	m := model{every: 0, notify: func(title, body string) error { sent = append(sent, title+"|"+body); return nil }}
	statuses := func(conclusion string) []RepoStatus {
		return []RepoStatus{{Repo: Repo{Name: "acme/api"}, Branch: "main", Checks: []Check{{Name: "build", Source: SourceActions, Status: "completed", Conclusion: conclusion, URL: "u"}}}}
	}
	step := func(msg statusesMsg) {
		next, cmd := m.Update(msg)
		m = next.(model)
		if cmd != nil {
			if n, ok := cmd().(notifiedMsg); ok {
				next, _ = m.Update(n)
				m = next.(model)
			}
		}
	}
	step(statusesMsg{statuses("success"), time.Now()})
	step(statusesMsg{statuses("success"), time.Now()})
	if len(sent) != 0 {
		t.Fatalf("nothing changed, but sent %q", sent)
	}
	step(statusesMsg{statuses("failure"), time.Now()})
	if len(sent) != 1 || sent[0] != "ghstat: 1 failed|✗ api: build" {
		t.Fatalf("sent %q", sent)
	}

	m.notify = func(string, string) error { return errNoNotify }
	step(statusesMsg{statuses("success"), time.Now()})
	if m.err != errNoNotify || !m.notifyFailed {
		t.Fatalf("failure not shown: %v", m.err)
	}
	m.err = nil
	step(statusesMsg{statuses("failure"), time.Now()})
	if m.err != nil {
		t.Fatal("a notification failure should be shown once")
	}
}

var errNoNotify = errors.New("notify-send not found")
