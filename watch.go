package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// watchOpts are `ghstat watch`'s settings.
type watchOpts struct {
	interval time.Duration // between fetches
	timeout  time.Duration // give up after this long
	grace    time.Duration // how long to wait for the commit and its first checks
	notify   notifier      // nil for none
}

// runWatch is `ghstat watch [owner/repo[:branch]]`: follow one branch's
// checks until they finish, then exit like `list --exit-status`.
func runWatch(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ghstat watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	interval := fs.Duration("interval", 10*time.Second, "time between checks")
	timeout := fs.Duration("timeout", time.Hour, "give up (exit 8) after this long")
	notify := fs.Bool("notify", true, "desktop notification when the checks finish")
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage:
  ghstat watch [flags] [owner/repo[:branch]]

Wait for a branch's checks to finish, printing each as it does, then exit 0
if they all passed, 1 if any failed, or 8 if --timeout passed first.

Without a repo, watch the current git checkout: the current branch on the
remote it pushes to, waiting for the local HEAD commit to reach GitHub, so
'git push && ghstat watch' works.

Flags:
`)
		fs.PrintDefaults()
	}
	// Flags may come after the repo, as in `ghstat watch acme/api --timeout 5m`.
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		positional, args = append(positional, fs.Arg(0)), fs.Args()[1:]
	}
	if len(positional) > 1 {
		fs.Usage()
		return fmt.Errorf("unexpected arguments: %v", positional[1:])
	}
	if *interval <= 0 {
		return fmt.Errorf("invalid --interval %v", *interval)
	}

	ctx := context.Background()
	var repo Repo
	var wantSHA string
	if len(positional) == 1 {
		name, branch, _ := strings.Cut(positional[0], ":")
		if owner, r, ok := strings.Cut(name, "/"); !ok || owner == "" || r == "" || strings.Contains(r, "/") {
			return fmt.Errorf("want owner/repo[:branch], got %q", positional[0])
		}
		repo = Repo{Name: name, Branch: branch}
	} else {
		var err error
		if repo, wantSHA, err = gitTarget(ctx, "."); err != nil {
			return err
		}
	}
	gh, err := newGitHub(ctx)
	if err != nil {
		return err
	}
	opts := watchOpts{interval: *interval, timeout: *timeout, grace: 2 * time.Minute}
	if *notify {
		opts.notify = desktopNotify
	}
	fetch := func(ctx context.Context) RepoStatus { return gh.fetchAll(ctx, []Repo{repo})[0] }
	return watch(ctx, stdout, repo, wantSHA, fetch, opts)
}

// watch polls fetch until the checks on the branch's head commit have all
// finished. With wantSHA, it first waits (up to opts.grace) for the branch
// to reach that commit.
func watch(ctx context.Context, out io.Writer, repo Repo, wantSHA string, fetch func(context.Context) RepoStatus, opts watchOpts) error {
	start := time.Now()
	label := repo.Name
	if repo.Branch != "" {
		label += ":" + cleanText(repo.Branch)
	}
	say := func(format string, a ...any) {
		fmt.Fprintf(out, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
	}
	seen := map[string]state{} // check → last state printed
	var sha string             // the head being watched
	var waitedSince time.Time  // when the head was first seen, for the grace period
	failures := 0
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(opts.interval):
			}
		}
		if time.Since(start) > opts.timeout {
			say("Gave up after %v with checks still running.", opts.timeout.Round(time.Second))
			return exitPending
		}
		s := fetch(ctx)
		if len(s.Checks) == 0 && len(s.Errors) > 0 {
			// A missing repo or branch won't fix itself; anything else might.
			failures++
			if failures >= 3 || permanent(s.Errors[0]) {
				return errors.New(s.Errors[0])
			}
			say("⚠ %s (retrying)", s.Errors[0])
			continue
		}
		failures = 0

		switch {
		case wantSHA != "" && s.SHA != wantSHA:
			if sha == "" {
				sha, waitedSince = s.SHA, time.Now()
				say("Waiting for %s to reach %s (GitHub has %s)…", short(wantSHA), label, short(s.SHA))
			}
			if time.Since(waitedSince) < opts.grace {
				continue
			}
			say("%s hasn't reached GitHub; watching %s instead.", short(wantSHA), short(s.SHA))
			wantSHA, sha, waitedSince, seen = "", s.SHA, time.Now(), map[string]state{}
		case s.SHA != sha:
			if sha != "" && wantSHA == "" {
				say("%s moved to %s.", label, short(s.SHA))
			}
			sha, waitedSince, seen = s.SHA, time.Now(), map[string]state{}
			say("Watching %s @ %s.", label, short(sha))
		}

		// Only checks on this commit: Actions runs on older commits are
		// what came before the push.
		var checks []Check
		for _, c := range s.Checks {
			if c.HeadSHA == "" || c.HeadSHA == sha {
				checks = append(checks, c)
			}
		}
		running := 0
		for _, c := range checks {
			st := c.State()
			if st == stateRunning {
				running++
			}
			if prev, ok := seen[c.Source+c.Name]; !ok || prev != st {
				seen[c.Source+c.Name] = st
				say("%s %s %s", st.style().Render(st.icon()), c.Name, graySt.Render(cmpOr(c.Conclusion, c.Status)))
			}
		}
		if len(checks) == 0 {
			if time.Since(waitedSince) < opts.grace {
				continue
			}
			say("No checks reported on %s after %v.", short(sha), opts.grace.Round(time.Second))
			return nil
		}
		if running > 0 {
			continue
		}

		done := RepoStatus{Repo: s.Repo, Branch: s.Branch, SHA: s.SHA, Checks: checks}
		c := done.Counts()
		summary := fmt.Sprintf("%d passed", c.Passed)
		if c.Failed > 0 {
			summary = fmt.Sprintf("%d failed, %s", c.Failed, summary)
		}
		if c.Other > 0 {
			summary += fmt.Sprintf(", %d skipped", c.Other)
		}
		took := time.Since(start).Round(time.Second)
		say("%s %s on %s @ %s (%v)", done.Worst().style().Render(done.Worst().icon()), summary, label, short(sha), took)
		if opts.notify != nil {
			title := "ghstat: " + label + " " + map[bool]string{true: "failed", false: "passed"}[c.Failed > 0]
			if err := opts.notify(title, summary+" @ "+short(sha)); err != nil {
				say("⚠ %v", err)
			}
		}
		return statusExit([]RepoStatus{done})
	}
}

func short(sha string) string { return sha[:min(7, len(sha))] }

// permanent reports whether a fetch error means the repo or branch doesn't
// exist (or can't be seen), so retrying is pointless.
func permanent(err string) bool {
	for _, s := range []string{"Could not resolve", "not found or no access", "no branch", "404 Not Found", "empty repository"} {
		if strings.Contains(err, s) {
			return true
		}
	}
	return false
}

// gitTarget is the repo, branch and commit of the checkout at dir: the
// current branch on the remote it pushes to (its upstream, else origin).
func gitTarget(ctx context.Context, dir string) (Repo, string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	branch, err := git("symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		if _, err := git("rev-parse", "--git-dir"); err != nil {
			return Repo{}, "", errors.New("not in a git checkout; run 'ghstat watch owner/repo[:branch]'")
		}
		return Repo{}, "", errors.New("HEAD is detached; run 'ghstat watch owner/repo:branch'")
	}
	remote, _ := git("config", "branch."+branch+".remote")
	remoteBranch := branch
	if merge, _ := git("config", "branch."+branch+".merge"); strings.HasPrefix(merge, "refs/heads/") {
		remoteBranch = strings.TrimPrefix(merge, "refs/heads/")
	}
	if remote == "" || remote == "." {
		remote = "origin"
	}
	remoteURL, err := git("remote", "get-url", remote)
	if err != nil {
		return Repo{}, "", fmt.Errorf("no git remote %q; run 'ghstat watch owner/repo:branch'", remote)
	}
	name, err := repoFromRemote(remoteURL)
	if err != nil {
		return Repo{}, "", err
	}
	sha, err := git("rev-parse", "HEAD")
	if err != nil {
		return Repo{}, "", errors.New("the branch has no commits yet")
	}
	return Repo{Name: name, Branch: remoteBranch}, sha, nil
}

// repoFromRemote is owner/repo from a git remote URL such as
// git@github.com:owner/repo.git or https://github.com/owner/repo.
func repoFromRemote(remote string) (string, error) {
	path := remote
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		path = u.Path
	} else if _, p, ok := strings.Cut(remote, ":"); ok && !strings.Contains(remote, "://") {
		path = p // scp-like: git@github.com:owner/repo.git
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[len(parts)-2] == "" || parts[len(parts)-1] == "" {
		return "", fmt.Errorf("can't tell the GitHub repo from remote %q; run 'ghstat watch owner/repo:branch'", remote)
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1], nil
}
