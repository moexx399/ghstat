<p align="center">
  <img src="assets/logo.svg" alt="ghstat logo" width="120" height="120">
</p>

<h1 align="center">ghstat</h1>

<p align="center">
  GitHub Actions and commit check status for your repos, as a TUI, a CLI
  summary and a tmux badge.
</p>

<p align="center">
  <a href="https://github.com/moexx399/ghstat/actions/workflows/ci.yml"><img src="https://github.com/moexx399/ghstat/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/moexx399/ghstat/releases/latest"><img src="https://img.shields.io/github/v/release/moexx399/ghstat" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/moexx399/ghstat" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/moexx399/ghstat" alt="License: Apache-2.0"></a>
</p>

GitHub status at a glance for the repos you care about: the latest GitHub
Actions run of each workflow and the checks on each branch's latest commit,
as a TUI for a tmux popup and a one-shot summary for the shell, plus cached
tmux status-bar badges for check results and open pull requests.

- **One view of many repos**: every workflow's latest run and every check
  run or commit status (including external CI such as Azure Pipelines or
  SonarQube), from a plain-text list of `owner/repo[:branch]`.
- **Keyboard TUI** that refreshes itself, filters down to what needs
  attention, and opens any check in the browser.
- **tmux badges** that never block the status bar: cached, refreshed in the
  background, one per repos file and branch.
- **`ghstat wrapped`**: a year in review across all of GitHub, as a
  terminal report, plain text or JSON.
- **Light on the API**: unchanged responses are revalidated with ETags,
  which GitHub doesn't count against the rate limit, and a rate limit is
  waited out rather than retried.
- Single static binary for macOS, Linux and Windows (amd64 and arm64);
  works with GitHub Enterprise Server.

```text
 ghstat  updated 17:56:18  ✗ 2 ⟳ 2 ⚠ 1 ✓ 6

 ▌ ✗ api                     ✗ 2 ⟳ 1 ✓ 3
   ✓ web                     ✓ 2
   ⟳ infrastructure-modules  ⟳ 1 ✓ 1
   ⚠ private-thing           could not fetch: GET /repos/acme/private-thing: 404 Not Found
 ── api · main @ 9f8e7d6 ─────────────────────────────────────
   A ✗ build        failure        3m
   A ⟳ deploy       in_progress    1m
   C ✗ integration  failure        15m
   C ✓ SonarCloud   success        30m
```

`A` is the latest run on the branch of each of the repo's active workflows,
however long ago it ran (re-runs replace earlier attempts; deleted and
disabled workflows, and ones never run on the branch, are left out). `C` is
a check run or commit status (external CI such as Azure Pipelines or
SonarQube) on the branch's latest commit.

## Install

```bash
brew tap moexx399/tap
brew trust --cask moexx399/tap/ghstat   # Homebrew 6+ requires trusting non-official taps
brew install --cask ghstat
```

On Windows, with [Scoop](https://scoop.sh):

```powershell
scoop bucket add moexx399 https://github.com/moexx399/scoop-bucket
scoop install moexx399/ghstat
```

Or with Go: `go install github.com/moexx399/ghstat@latest`.

Releases after v1.2.1 carry GitHub build provenance attestations for the
archives and `checksums.txt`. To check that a download was built by this
repository's release workflow:

```bash
gh attestation verify ghstat_<version>_<os>_<arch>.tar.gz -R moexx399/ghstat
```

## Setup

List repos in `~/.config/ghstat/repos.conf` (or under `$XDG_CONFIG_HOME`,
on macOS too; set `$GHSTAT_CONFIG` for another file), one per line. Without a branch, the repo's default
branch is used:

```text
# owner/repo[:branch]
acme/api
acme/web:develop
```

If that file does not exist, the old `ghws` script's `~/.config/ghws/repos.conf`
is used.

The GitHub token comes from `$GH_TOKEN`, `$GITHUB_TOKEN`, or `gh auth token`
(so being logged in with the GitHub CLI is enough). Set `$GH_HOST` for GitHub
Enterprise Server, or `$GITHUB_API_URL` for any other API root.

### Token permissions

ghstat only reads. Use `gh auth login` or a classic token with the `repo`
scope, which covers everything, including private repos and `wrapped`'s
security alert counts. For public repos only, `public_repo` is enough
(`wrapped` then reports the repos whose alerts it can't read rather than
failing).

Fine-grained personal access tokens only partly work: GitHub lets only
classic tokens, OAuth apps and GitHub Apps read check runs, so with a
fine-grained token each repo shows its Actions runs and commit statuses
alongside an error for the check runs.

## Usage

```text
ghstat [--refresh 1m] [--notify]
                          interactive TUI (prints the list when piped)
ghstat list               print every repo's checks once
ghstat list --json        the same as JSON, for scripts
ghstat watch [owner/repo[:branch]]
                          wait for a branch's checks to finish (default: this checkout)
ghstat badge [--ttl 5m]   print the cached check-results badge for tmux
ghstat badge prs [--since 7d] [--ttl 5m]
                          print the cached open pull request badge for tmux
ghstat wrapped [--year 2025] [--top 15] [--output text|plain|json]
                          your year on GitHub, overall and by repo
ghstat version            print the version
```

All take `--config FILE` and `--branch BRANCH` (check that branch in every
repo; the PR badge counts open PRs into any branch).

| TUI keys | |
|---|---|
| `↑`/`↓`, `j`/`k` | move |
| `tab`/`enter`, `shift+tab`/`esc` | into / out of a repo's checks |
| `enter` on a check | its log: the failed step's output (or the end of the log) for GitHub Actions checks; `↑`/`↓` scroll, `esc` back |
| `o` | open the selected check, or the repo's Actions page, in the browser |
| `R` | re-run: the selected Actions job, the failed jobs of the selected workflow run, or on a repo every failed run (asks first) |
| `f` | only repos with failing, running or unreachable checks |
| `r` | refresh (also automatic every `--refresh`) |
| `q` | quit |

### Watch

`ghstat watch` follows one branch until its checks finish, printing each
check as it changes, then sends a desktop notification and exits `0` if
everything passed or `1` if anything failed (`8` if `--timeout`, an hour by
default, runs out first):

```sh
git push && ghstat watch
```

Run in a git checkout, it watches the current branch on the remote it
pushes to (its upstream, else `origin`) and first waits for your local
`HEAD` commit to reach GitHub, so it doesn't report on the commit before
your push. Only checks on that commit count: Actions runs left over from
earlier commits are ignored. If the commit never arrives (say, you didn't
push) it watches GitHub's head after two minutes. Name a repo to watch
anything else: `ghstat watch acme/api:main`. `--interval` (default `10s`)
sets how often it checks, and `--notify=false` turns the notification off.

### Notifications

`ghstat --notify` shows a desktop notification when a check the TUI is
watching fails or passes: a running check finishing, a failing one going
green, or a re-run failing again (passing again isn't news). One
notification covers everything that changed in a refresh, failures first.
Checks seen for the first time don't notify, so opening the TUI is quiet.

Notifications use `notify-send` on Linux (from libnotify), `osascript` on
macOS and the built-in toast API through PowerShell on Windows. If they
can't be shown, the TUI says so once.

### Scripting

`ghstat list --json` prints every repo's branch, head commit, overall state
(`passed`, `running`, `failed`, `skipped`, `unknown`, or `unreachable` when it
couldn't be read), counts, errors and each check's name, source (`actions` or
`commit`), state, raw status and conclusion, URL and `updated_at`, plus totals
and an overall `state`:

```sh
ghstat list --json | jq -r '.repos[] | select(.state == "failed") | .repo'
```

With `--exit-status`, `list` exits like `gh pr checks`: `1` if any check
failed or a repo couldn't be read, `8` if nothing failed but checks are still
running, and `0` otherwise. It works with or without `--json`:

```sh
ghstat list --exit-status >/dev/null || echo "CI needs attention"
```

### Wrapped

`ghstat wrapped` is a year in review for the signed-in user across all of
GitHub (not just the repos file): the current year up to today, or any
`--year`.

- **In numbers**: contributions and active days, commits, pull requests
  opened and merged (with lines added and removed and the median time to
  merge), reviews, PR approvals (and how many were bot PRs such as
  Dependabot's), change requests, issues opened, repos created, and
  security vulnerabilities you fixed (Dependabot alerts by severity, and
  secret scanning alerts you resolved).
  Commits, PRs, issues and reviews are also counted through search, because
  the contribution graph can leave out private repos; contributions, active
  days and streaks come from the graph alone.
- **Highlights**: top repo, most reviewed repo, top languages, longest and
  current streaks, busiest day, favourite weekday, biggest merged PR, and a
  persona for the year.
- **Month by month**: a sparkline of contributions.
- **By repo**: commits, PRs opened and merged, reviews, approvals, issues,
  lines changed and security fixes per repo (`--top 0` for every repo).

`--output plain` prints the same review without colors, columns or charts, so
it pastes cleanly into a Word document or a team chat. Private repos are listed
by name, so check it before sharing.
`--output json` (or `--json`) prints the same numbers for scripting.

Commits are counted the way your profile's contribution graph counts them
(default branch, not forks). Security fixes count only what can be traced to
you. GitHub does not record who fixed a Dependabot alert, so one counts only if
every change to its manifest in the 15 minutes before it closed was yours: a PR
you wrote, a bot's PR you merged, or a commit you pushed. Anything else is left
out, so this can undercount. Code scanning alerts are not counted, because
nothing ties them to who fixed them. Secret scanning counts only alerts you
resolved yourself. All of these need a token that can read the repo's security
alerts, and repos whose alerts it cannot read are reported. Merged PR details cover at most the 1,000 most recent
(a GitHub search limit); the total is always exact.

### tmux

```tmux
# prefix + G: GitHub CI status popup
bind G display-popup -E -w 95% -h 95% ghstat
# Open PRs active in the last week, and check results, in the status bar
set -ag status-right " #(ghstat badge prs --since 7d) #(ghstat badge) "
```

Badges never wait on GitHub: each prints its cached text and, once that is
older than `--ttl`, refreshes it in the background for the next status-bar
tick (one refresh at a time per badge).

- `ghstat badge` shows `GH ✓ ok` when everything passed, otherwise counts of
  failing `✗`, running `⟳` and passing `✓` checks and unreachable repos `⚠`.
  Running `ghstat` or `ghstat list` also updates it.
- `ghstat badge prs` shows `PR 9`: the open pull requests across every repo
  in the file, fetched in one GraphQL request. `--since 36h`, `7d` or `2w`
  counts only PRs updated within that time, leaving out stale ones. Each
  `--since` value has its own cache, so several can sit side by side.

Each `--config` file and `--branch` also gets its own cache, so badges for
different repo lists (say, work and personal) can sit side by side too.

Either shows `⚠ setup` when there is no repos file or token.

### Other status bars and prompts

`--format` renders the same cached badge for other tools: `tmux` (the
default), `plain` (no colours), `json`, `starship`, `waybar` and
`sketchybar`. Every format shares one cache, so mixing them costs nothing
extra.

- **plain**: `GH ✗ 2 ⟳ 1 ✓ 5`, `GH ✓ ok`, `PR 3`.
- **json**: `{"kind":"ci","failed":2,"running":1,"passed":5,"unreachable":0,"open":0,"setup":false,"state":"failed","text":"GH ✗ 2 ⟳ 1 ✓ 5"}`.
  `state` is `failed`, `running`, `unreachable`, `setup` or `ok` for checks,
  and `open`, `none`, `unreachable` or `setup` for PRs.
- **starship**: the plain text, but nothing at all when every check passed
  (or no PRs are open), so the module disappears from the prompt:

  ```toml
  # ~/.config/starship.toml
  [custom.ghstat]
  command = "ghstat badge --format starship"
  when = true
  style = "bold red"
  format = "[$output]($style) "
  ```

- **waybar**: JSON with `text`, `tooltip`, and `class`/`alt` set to the
  state, for styling `#custom-ghstat.failed` and so on:

  ```json
  "custom/ghstat": {
    "exec": "ghstat badge --format waybar",
    "return-type": "json",
    "interval": 30
  }
  ```

- **sketchybar**: one `sketchybar --set` argument per line (`label=…`,
  `label.color=0xff…` by state, `icon=GH`):

  ```sh
  # plugins/ghstat.sh
  IFS=$'\n'
  sketchybar --set "$NAME" $(ghstat badge --format sketchybar)
  ```

## API usage

Each refresh makes one GraphQL request for every repo's branch head and the
check runs and commit statuses GitHub rolls up for it (what GitHub shows as
the commit's checks), plus two REST requests per repo for its workflows and
recent runs. The first refresh also makes one per active workflow that has no
run among the branch's 100 most recent; those results are remembered for the
rest of the session. REST requests send `If-None-Match`, so in the TUI
anything unchanged since the last refresh costs nothing against the 5,000
requests an hour GitHub allows. If the GraphQL request fails (an older GitHub
Enterprise Server, say), ghstat falls back to reading heads and checks over
REST. If GitHub
does rate-limit ghstat, repos show `retry after HH:MM:SS` and automatic
refreshes pause until then. The PR badge is a single GraphQL query.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md): run `go test -race ./...` and
`go vet ./...`, and add a changelog fragment with `changie new`.

## License

[Apache License 2.0](LICENSE).
