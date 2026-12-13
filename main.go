// Command ghstat shows GitHub Actions and commit check status for a list
// of repos: as a TUI, a one-shot CLI summary, or a cached tmux status badge.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"
)

var version = "dev"

func main() {
	err := run(os.Args[1:], os.Stdout, os.Stderr)
	var code exitCode
	switch {
	case errors.As(err, &code):
		os.Exit(int(code))
	case errors.Is(err, flag.ErrHelp):
	case err != nil:
		fmt.Fprintln(os.Stderr, "ghstat:", err)
		os.Exit(1)
	}
}

const usage = `Usage:
  ghstat [flags]              interactive TUI (prints the list when not on a terminal)
  ghstat list [flags]         print every repo's checks once (--json for scripts)
  ghstat badge [ci] [flags]   cached status-bar badge of check results
  ghstat badge prs [flags]    cached status-bar badge of open PRs (--since 7d)
  ghstat watch [owner/repo[:branch]]
                              wait for a branch's checks to finish (default: this checkout)
  ghstat wrapped [flags]      your year on GitHub: commits, PRs, reviews, security fixes
  ghstat version

Repos come from a file with one owner/repo[:branch] per line (default branch
when omitted). The GitHub token is $GH_TOKEN, $GITHUB_TOKEN, or 'gh auth token';
set $GH_HOST for GitHub Enterprise Server.

With --exit-status, list exits 1 if a check failed or a repo could not be
read, 8 if checks are still running, and 0 when everything passed.

Flags:
`

func run(args []string, stdout, stderr io.Writer) error {
	cmd := "tui"
	if len(args) > 0 && slices.Contains([]string{"list", "badge", "tui", "version", "wrapped", "watch"}, args[0]) {
		cmd, args = args[0], args[1:]
	}
	kind := "ci"
	if cmd == "badge" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kind, args = args[0], args[1:]
		if kind != "ci" && kind != "prs" {
			return fmt.Errorf("unknown badge %q: want ci or prs", kind)
		}
	}
	if cmd == "version" {
		fmt.Fprintln(stdout, version)
		return nil
	}
	if cmd == "wrapped" {
		return runWrapped(args, stdout, stderr)
	}
	if cmd == "watch" {
		return runWatch(args, stdout, stderr)
	}

	fs := flag.NewFlagSet("ghstat "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	config := fs.String("config", defaultConfigPath(), "repos file")
	branch := fs.String("branch", "", "check this branch in every repo")
	var refreshEvery, ttl time.Duration
	var refresh, asJSON, exitStatus, notify bool
	var since, format string
	switch cmd {
	case "list":
		fs.BoolVar(&asJSON, "json", false, "print the checks as JSON")
		fs.BoolVar(&exitStatus, "exit-status", false, "exit 1 if a check failed or a repo could not be read, 8 if checks are still running")
	case "tui":
		fs.DurationVar(&refreshEvery, "refresh", time.Minute, "auto-refresh interval (0 to disable)")
		fs.BoolVar(&notify, "notify", false, "desktop notification when a check fails or passes")
	case "badge":
		fs.DurationVar(&ttl, "ttl", 5*time.Minute, "how long a cached badge is fresh")
		fs.BoolVar(&refresh, "refresh", false, "fetch and rewrite the cached badge (run in the background by badge)")
		fs.StringVar(&format, "format", "tmux", "output format: "+strings.Join(badgeFormats, ", "))
		if kind == "prs" {
			fs.StringVar(&since, "since", "", "only count PRs updated within this long, e.g. 36h, 7d or 2w")
		}
	}
	fs.Usage = func() {
		fmt.Fprint(stderr, usage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	ctx := context.Background()
	if cmd == "badge" {
		lookback, err := parseSince(since)
		if err != nil {
			return err
		}
		if !slices.Contains(badgeFormats, format) {
			return fmt.Errorf("invalid --format %q: want one of %s", format, strings.Join(badgeFormats, ", "))
		}
		b := badgeJob{kind: kind, config: *config, branch: *branch, since: since, lookback: lookback}
		return b.run(ctx, stdout, ttl, refresh, format)
	}

	repos, err := loadRepos(*config, *branch)
	if err != nil {
		return err
	}
	gh, err := newGitHub(ctx)
	if err != nil {
		return err
	}
	f, isFile := stdout.(*os.File)
	if cmd == "list" || !isFile || !term.IsTerminal(f.Fd()) {
		width := 120
		if isFile {
			if w, _, err := term.GetSize(f.Fd()); err == nil && w > 0 {
				width = w
			}
		}
		statuses := gh.fetchAll(ctx, repos)
		writeBadgeCache(badgeName("ci", "", *config, *branch), statuses)
		if asJSON {
			err = writeListJSON(stdout, statuses, gh.base)
		} else {
			_, err = io.WriteString(stdout, renderList(statuses, width))
		}
		if err == nil && exitStatus {
			err = statusExit(statuses)
		}
		return err
	}
	m := newModel(gh, repos, refreshEvery)
	m.badge = badgeName("ci", "", *config, *branch)
	if notify {
		m.notify = desktopNotify
	}
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

// badgeJob is one `ghstat badge` invocation.
type badgeJob struct {
	kind, config, branch string
	since                string        // as given, to tell caches apart
	lookback             time.Duration // only PRs updated within this
}

// run prints the cached badge, starting a background refresh when it is
// stale; with refresh, it is that background refresh.
func (b badgeJob) run(ctx context.Context, stdout io.Writer, ttl time.Duration, refresh bool, format string) error {
	cache, err := newBadgeCache(badgeName(b.kind, b.since, b.config, b.branch), ttl)
	if err != nil {
		return err
	}
	if refresh {
		unlock, ok := cache.lock(time.Now())
		if !ok {
			return nil // another refresh is running
		}
		defer unlock()
		data, err := json.Marshal(b.fetch(ctx))
		if err != nil {
			return err
		}
		return cache.write(string(data))
	}
	text, fresh := cache.read(time.Now())
	var data badgeData
	if json.Unmarshal([]byte(text), &data) == nil && data.Kind == b.kind {
		fmt.Fprint(stdout, data.render(format))
	} else {
		fresh = false // nothing cached yet, or unreadable
	}
	if !fresh {
		args := []string{"badge", b.kind, "--refresh", "--config", b.config, "--branch", b.branch}
		if b.since != "" {
			args = append(args, "--since", b.since)
		}
		return startRefresh(args)
	}
	return nil
}

// fetch reads what the badge shows, or a setup warning when nothing could
// be fetched (no repos file or token), so the status bar shows the problem.
func (b badgeJob) fetch(ctx context.Context) badgeData {
	repos, err := loadRepos(b.config, b.branch)
	if err == nil {
		var gh *github
		if gh, err = newGitHub(ctx); err == nil {
			if b.kind == "ci" {
				return ciBadge(gh.fetchAll(ctx, repos))
			}
			var since time.Time
			if b.lookback > 0 {
				since = time.Now().Add(-b.lookback)
			}
			var counts []PRCount
			if counts, err = gh.openPRs(ctx, repos, since); err == nil {
				return prBadge(counts)
			}
		}
	}
	return badgeData{Kind: b.kind, Setup: true}
}

// writeBadgeCache refreshes the named CI badge from statuses fetched for
// other reasons, so the status bar catches up with what the user just saw.
func writeBadgeCache(name string, statuses []RepoStatus) {
	if cache, err := newBadgeCache(name, 0); err == nil {
		if data, err := json.Marshal(ciBadge(statuses)); err == nil {
			cache.write(string(data))
		}
	}
}

// runWrapped is `ghstat wrapped`: the user's year on GitHub.
func runWrapped(args []string, stdout, stderr io.Writer) error {
	now := time.Now()
	fs := flag.NewFlagSet("ghstat wrapped", flag.ContinueOnError)
	fs.SetOutput(stderr)
	year := fs.Int("year", now.Year(), "the year to look back on (the current one runs to today)")
	top := fs.Int("top", 15, "repos in the per-repo breakdown (0 for all)")
	asJSON := fs.Bool("json", false, "print the numbers as JSON (same as --output json)")
	output := fs.String("output", "text", "output format: text, plain (to paste into a document or chat) or json")
	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage:\n  ghstat wrapped [flags]\n\nYour year across all of GitHub, overall and by repo.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *top < 0 {
		return fmt.Errorf("invalid --top %d", *top)
	}
	switch *output {
	case "text", "plain", "json":
	default:
		return fmt.Errorf("invalid --output %q: want text, plain or json", *output)
	}
	if *asJSON {
		if *output != "text" && *output != "json" {
			return fmt.Errorf("--json and --output %s conflict", *output)
		}
		*output = "json"
	}
	from, to, err := yearRange(*year, now)
	if err != nil {
		return err
	}
	ctx := context.Background()
	gh, err := newGitHub(ctx)
	if err != nil {
		return err
	}
	f, isFile := stdout.(*os.File)
	tty := isFile && term.IsTerminal(f.Fd())
	if tty && *output != "json" {
		fmt.Fprintf(stderr, "Gathering your %d on GitHub…\r", *year)
	}
	w, err := gh.wrapped(ctx, from, to)
	if tty && *output != "json" {
		fmt.Fprint(stderr, "\r\033[K")
	}
	if err != nil {
		return err
	}
	switch *output {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(w)
	case "plain":
		_, err = io.WriteString(stdout, renderWrappedPlain(w, *top))
		return err
	}
	width := 100
	if tty {
		if tw, _, err := term.GetSize(f.Fd()); err == nil && tw > 0 {
			width = tw
		}
	}
	_, err = io.WriteString(stdout, renderWrapped(w, *top, width))
	return err
}
