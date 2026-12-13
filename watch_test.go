package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// script is a fetch that returns each status in turn, then the last again.
func script(steps ...RepoStatus) (func(context.Context) RepoStatus, *int) {
	n := 0
	return func(context.Context) RepoStatus {
		s := steps[min(n, len(steps)-1)]
		n++
		return s
	}, &n
}

func head(sha string, checks ...Check) RepoStatus {
	return RepoStatus{Repo: Repo{Name: "acme/api", Branch: "main"}, Branch: "main", SHA: sha, Checks: checks}
}

func ck(source, name, status, conclusion, headSHA string) Check {
	return Check{Name: name, Source: source, Status: status, Conclusion: conclusion, HeadSHA: headSHA}
}

var fastWatch = watchOpts{interval: time.Millisecond, timeout: time.Minute, grace: 50 * time.Millisecond}

func TestWatch(t *testing.T) {
	repo := Repo{Name: "acme/api", Branch: "main"}
	var notices []string
	opts := fastWatch
	opts.notify = func(title, body string) error { notices = append(notices, title+"|"+body); return nil }

	// Pushed bbb: GitHub still has aaa, whose old run passed; then bbb's
	// checks queue, run and one fails.
	fetch, calls := script(
		head("aaa1111", ck(SourceActions, "build", "completed", "success", "aaa1111")),
		head("bbb2222", ck(SourceActions, "build", "completed", "success", "aaa1111")), // old run, not bbb's
		head("bbb2222", ck(SourceActions, "build", "queued", "", "bbb2222"), ck(SourceCommit, "test", "in_progress", "", "")),
		head("bbb2222", ck(SourceActions, "build", "completed", "success", "bbb2222"), ck(SourceCommit, "test", "in_progress", "", "")),
		head("bbb2222", ck(SourceActions, "build", "completed", "success", "bbb2222"), ck(SourceCommit, "test", "completed", "failure", "")),
	)
	var out strings.Builder
	err := watch(context.Background(), &out, repo, "bbb2222", fetch, opts)
	if !errors.Is(err, exitFailed) {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	if *calls != 5 {
		t.Fatalf("%d fetches", *calls)
	}
	text := out.String()
	for _, s := range []string{
		"Waiting for bbb2222 to reach acme/api:main (GitHub has aaa1111)",
		"Watching acme/api:main @ bbb2222.",
		"⟳ build queued", "⟳ test in_progress", "✓ build success", "✗ test failure",
		"1 failed, 1 passed on acme/api:main @ bbb2222",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("output lacks %q:\n%s", s, text)
		}
	}
	if strings.Count(text, "test in_progress") != 1 {
		t.Errorf("unchanged checks printed again:\n%s", text)
	}
	if len(notices) != 1 || notices[0] != "ghstat: acme/api:main failed|1 failed, 1 passed @ bbb2222" {
		t.Fatalf("notices %q", notices)
	}

	// All passing exits 0.
	fetch, _ = script(head("ccc", ck(SourceCommit, "test", "completed", "success", "")))
	if err := watch(context.Background(), &out, repo, "", fetch, fastWatch); err != nil {
		t.Fatal(err)
	}
}

func TestWatchGivesUp(t *testing.T) {
	repo := Repo{Name: "acme/api", Branch: "main"}
	var out strings.Builder

	// The local commit never reaches GitHub: after the grace period, watch
	// what is there.
	fetch, _ := script(head("aaa", ck(SourceCommit, "test", "completed", "success", "")))
	if err := watch(context.Background(), &out, repo, "unpushed", fetch, fastWatch); err != nil || !strings.Contains(out.String(), "unpushe hasn't reached GitHub; watching aaa instead") {
		t.Fatalf("%v\n%s", err, out.String())
	}

	// No checks ever: say so and exit 0.
	out.Reset()
	fetch, _ = script(head("aaa"))
	if err := watch(context.Background(), &out, repo, "", fetch, fastWatch); err != nil || !strings.Contains(out.String(), "No checks reported on aaa") {
		t.Fatalf("%v\n%s", err, out.String())
	}

	// Still running at the timeout: exit 8.
	out.Reset()
	opts := fastWatch
	opts.timeout = 20 * time.Millisecond
	fetch, _ = script(head("aaa", ck(SourceCommit, "test", "in_progress", "", "")))
	if err := watch(context.Background(), &out, repo, "", fetch, opts); !errors.Is(err, exitPending) {
		t.Fatalf("timeout: %v", err)
	}

	// A missing branch fails at once; a passing glitch is retried.
	missing, _ := script(RepoStatus{Errors: []string{`acme/api: no branch "nope"`}})
	if err := watch(context.Background(), &out, repo, "", missing, fastWatch); err == nil || !strings.Contains(err.Error(), "no branch") {
		t.Fatalf("missing branch: %v", err)
	}
	out.Reset()
	glitch, calls := script(RepoStatus{Errors: []string{"502 Bad Gateway"}}, head("aaa", ck(SourceCommit, "test", "completed", "success", "")))
	if err := watch(context.Background(), &out, repo, "", glitch, fastWatch); err != nil || *calls != 2 || !strings.Contains(out.String(), "retrying") {
		t.Fatalf("glitch: %v after %d\n%s", err, *calls, out.String())
	}
}

func TestRepoFromRemote(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:acme/api.git":            "acme/api",
		"git@github.com:acme/api":                "acme/api",
		"https://github.com/acme/api.git":        "acme/api",
		"https://github.com/acme/api/":           "acme/api",
		"ssh://git@github.com/acme/api.git":      "acme/api",
		"https://ghe.example.com/team/svc.git":   "team/svc",
		"https://user:tok@github.com/acme/api":   "acme/api",
		"ssh://git@ssh.github.com:443/acme/api":  "acme/api",
		"git@github-work:acme/api.git":           "acme/api", // ssh config alias
		"https://github.com/acme/api.git?x=1#ab": "acme/api",
	} {
		if got, err := repoFromRemote(remote); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", remote, got, err, want)
		}
	}
	if _, err := repoFromRemote("nonsense"); err == nil {
		t.Error("nonsense remote should fail")
	}
}

func TestGitTarget(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if _, _, err := gitTarget(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "not in a git checkout") {
		t.Fatalf("not a checkout: %v", err)
	}
	git("init", "-q", "-b", "feature")
	git("commit", "-q", "--allow-empty", "-m", "x")
	sha := git("rev-parse", "HEAD")
	if _, _, err := gitTarget(context.Background(), dir); err == nil || !strings.Contains(err.Error(), `no git remote "origin"`) {
		t.Fatalf("no remote: %v", err)
	}
	git("remote", "add", "origin", "git@github.com:acme/api.git")
	if r, got, err := gitTarget(context.Background(), dir); err != nil || r != (Repo{Name: "acme/api", Branch: "feature"}) || got != sha {
		t.Fatalf("origin: %+v %s %v", r, got, err)
	}
	// The branch pushes elsewhere, under another name.
	git("remote", "add", "fork", "https://github.com/me/api-fork.git")
	git("config", "branch.feature.remote", "fork")
	git("config", "branch.feature.merge", "refs/heads/my-feature")
	if r, _, err := gitTarget(context.Background(), filepath.Join(dir, ".")); err != nil || r != (Repo{Name: "me/api-fork", Branch: "my-feature"}) {
		t.Fatalf("upstream: %+v %v", r, err)
	}
	git("checkout", "-q", "--detach")
	if _, _, err := gitTarget(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "detached") {
		t.Fatalf("detached: %v", err)
	}
}
