# ghstat

GitHub status at a glance for the repos you care about: the latest GitHub
Actions run of each workflow and the checks on each branch's latest commit,
as a TUI for a tmux popup and a one-shot summary for the shell, plus cached
tmux status-bar badges for check results and open pull requests.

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

## Usage

```text
ghstat [--refresh 1m]     interactive TUI (prints the list when piped)
ghstat list               print every repo's checks once
ghstat badge [--ttl 5m]   print the cached check-results badge for tmux
ghstat badge prs [--since 7d] [--ttl 5m]
                          print the cached open pull request badge for tmux
ghstat wrapped [--year 2025] [--top 15] [--output text|plain|json]
                          your year on GitHub, overall and by repo
```

All take `--config FILE` and `--branch BRANCH` (check that branch in every
repo; the PR badge counts open PRs into any branch).

| TUI keys | |
|---|---|
| `↑`/`↓`, `j`/`k` | move |
| `tab`/`enter`, `shift+tab`/`esc` | into / out of a repo's checks |
| `o` | open the selected check, or the repo's Actions page, in the browser |
| `f` | only repos with failing, running or unreachable checks |
| `r` | refresh (also automatic every `--refresh`) |
| `q` | quit |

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
