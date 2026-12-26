package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// odd has C0, C1, DEL, bidirectional and zero-width characters and a line of
// its own, then text that must stay as it is.
const odd = "\x1b]0;t\x07\x1b[2J\u009b31m\x7f\u202e\u200b\r\nFORGED é日本👩\u200d💻"

var ownColor = regexp.MustCompile("\x1b\\[[0-9;]*m")

// checkClean fails if out has a special character other than ghstat's own
// colors and newlines, or if outside text starts a line.
func checkClean(t *testing.T, name, out string) {
	t.Helper()
	plain := ownColor.ReplaceAllString(out, "")
	if i := strings.IndexFunc(plain, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' || unicode.Is(unicode.Bidi_Control, r) || r == '\u200b'
	}); i >= 0 {
		t.Errorf("%s: special character in output: %q", name, plain[max(0, i-30):min(len(plain), i+30)])
	}
	if regexp.MustCompile(`(?m)^\s*FORGED`).MatchString(plain) {
		t.Errorf("%s: outside text started a line:\n%s", name, plain)
	}
}

// oddGitHub serves odd in every text field ghstat shows. The rollup answers
// for GraphQL unless rest is set.
func oddGitHub(t *testing.T, rest bool) *httptest.Server {
	t.Helper()
	const sha = "0123456789abcdef"
	at := "2026-01-01T00:00:02Z"
	job := map[string]any{"id": 5, "name": "job" + odd, "status": "completed", "conclusion": "failure", "html_url": "u",
		"steps": []any{map[string]any{"name": "step" + odd, "conclusion": "failure", "number": 1}}}
	run := map[string]any{"id": 9, "workflow_id": 1, "head_sha": sha, "status": "completed", "conclusion": "failure", "html_url": "u", "updated_at": at}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch p := strings.TrimPrefix(r.URL.Path, "/repos/acme/api"); {
		case p == "/graphql" && rest:
		case p == "/graphql":
			body = map[string]any{"data": map[string]any{
				"r0": map[string]any{"defaultBranchRef": map[string]any{"name": "dev" + odd, "target": map[string]any{"oid": sha,
					"statusCheckRollup": map[string]any{"contexts": map[string]any{"nodes": []any{
						map[string]any{"__typename": "CheckRun", "name": "check" + odd, "status": "COMPLETED", "conclusion": "ODD" + odd, "url": "https://x/" + odd, "startedAt": at},
						map[string]any{"__typename": "StatusContext", "context": "status" + odd, "state": "SUCCESS", "targetUrl": "u", "createdAt": at},
					}}}}}},
				"r1": nil,
			}, "errors": []any{map[string]any{"path": []string{"r1"}, "message": "gone" + odd}}}
		case p == "":
			body = map[string]any{"default_branch": "dev" + odd}
		case p == "/actions/workflows":
			body = map[string]any{"workflows": []any{map[string]any{"id": 1, "name": "workflow" + odd, "state": "active"}}}
		case p == "/actions/runs":
			body = map[string]any{"workflow_runs": []any{run}}
		case p == "/actions/runs/9/jobs":
			body = map[string]any{"jobs": []any{job}}
		case p == "/actions/jobs/5/logs":
			fmt.Fprint(w, at+" ##[error]log"+odd+"\n")
			return
		case p == "/commits/"+sha+"/check-runs":
			body = map[string]any{"check_runs": []any{map[string]any{"name": "check" + odd, "status": "completed", "conclusion": "odd" + odd, "html_url": "https://x/" + odd, "started_at": at}}}
		case p == "/commits/"+sha+"/status":
			body = map[string]any{"statuses": []any{map[string]any{"context": "status" + odd, "state": "success", "target_url": "u", "updated_at": at}}}
		case strings.HasPrefix(p, "/commits/dev"):
			body = map[string]any{"sha": sha}
		}
		if body == nil {
			w.WriteHeader(http.StatusForbidden)
			body = map[string]any{"message": "denied" + odd}
		}
		json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	return srv
}

func TestCleanDisplayedText(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(0) // termenv.TrueColor, to check that ghstat's colors stay
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })
	for _, rest := range []bool{false, true} {
		t.Run(fmt.Sprintf("rest=%v", rest), func(t *testing.T) {
			srv := oddGitHub(t, rest)
			conf := filepath.Join(t.TempDir(), "repos.conf")
			if err := os.WriteFile(conf, []byte("acme/api\nacme/gone\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			var out, errOut strings.Builder
			if err := run([]string{"list", "--config", conf}, &out, &errOut); err != nil {
				t.Fatal(err)
			}
			checkClean(t, "list", out.String())
			for _, want := range []string{"workflow", "check", "status", "could not fetch", "FORGED é日本👩\u200d💻", failSt.Render("A✗"), passSt.Render("C✓")} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("list lacks %q:\n%s", want, out.String())
				}
			}

			out.Reset()
			if err := run([]string{"list", "--json", "--config", conf}, &out, &errOut); err != nil {
				t.Fatal(err)
			}
			checkClean(t, "json", out.String())
			var list jsonList
			if err := json.Unmarshal([]byte(out.String()), &list); err != nil {
				t.Fatal(err)
			}
			if r := list.Repos[0]; r.Branch != "dev"+odd || len(r.Checks) != 3 || len(list.Repos[1].Errors) == 0 {
				t.Errorf("json incomplete: %+v", r)
			}

			gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
			repos := []Repo{{Name: "acme/api"}, {Name: "acme/gone"}}
			m := newModel(gh, repos, 0)
			m.width, m.height = 160, 40
			m = update(t, m, statusesMsg{gh.fetchAll(context.Background(), repos), time.Now()})
			press := func(k string) (cmd tea.Cmd) {
				var next tea.Model
				next, cmd = m.key(k)
				m = next.(model)
				return cmd
			}
			checkClean(t, "TUI repos", m.View())
			press("enter")
			checkClean(t, "TUI checks", m.View())
			if v := m.View(); !strings.Contains(v, "workflow") || !strings.Contains(v, "é日本👩\u200d💻") {
				t.Errorf("checks missing:\n%s", v)
			}
			press("R")
			checkClean(t, "TUI confirm", m.View())
			m = update(t, m, press("y")()) // refused, with a message
			if m.err == nil {
				t.Error("re-run should fail")
			}
			checkClean(t, "TUI error", m.View())
			m = update(t, m, findMsg[logMsg](t, press("enter")))
			// A log has lines of its own.
			checkClean(t, "TUI log", strings.ReplaceAll(m.View(), "  FORGED", "  log line"))
			for _, want := range []string{"job", "failed at: step", "log"} {
				if !strings.Contains(m.View(), want) {
					t.Errorf("log lacks %q:\n%s", want, m.View())
				}
			}
			press("esc")
			press("esc")
			press("down")
			checkClean(t, "TUI unreachable", m.View())
		})
	}
}

func TestCleanWatchAndErrors(t *testing.T) {
	srv := oddGitHub(t, false)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	var out strings.Builder
	repo := Repo{Name: "acme/api"}
	fetch := func(ctx context.Context) RepoStatus { return gh.fetchAll(ctx, []Repo{repo})[0] }
	if err := watch(context.Background(), &out, repo, "", fetch, watchOpts{interval: time.Millisecond, timeout: time.Minute}); err == nil {
		t.Error("watch should report the failed check")
	}
	checkClean(t, "watch", out.String())
	if !strings.Contains(out.String(), "workflow") {
		t.Errorf("watch output:\n%s", out.String())
	}
	if _, err := gh.get(context.Background(), "/repos/acme/gone", nil); err == nil {
		t.Error("no error")
	} else {
		checkClean(t, "get error", err.Error())
	}
}

func TestCleanWrapped(t *testing.T) {
	w := &Wrapped{Login: "me" + odd, Name: "Zoë" + odd, Year: 2025, Commits: 1,
		Repos:     []RepoWrapped{{Name: "acme/api" + odd, Language: "Go" + odd, Commits: 1}},
		Languages: []NameCount{{"Go" + odd, 1}},
		BiggestPR: &PRRef{Title: "title" + odd, URL: "https://x/" + odd, Repo: "acme/api" + odd},
		Warnings:  []string{"warning" + odd},
	}
	w.clean()
	checkClean(t, "wrapped", renderWrapped(w, 0, 200))
	checkClean(t, "plain", renderWrappedPlain(w, 0))
	if !strings.Contains(renderWrappedPlain(w, 0), "Zoë") {
		t.Error("name changed")
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"a\x00b\x1b[2Jc\x07\x7f": "a\ufffdb\ufffd[2Jc\ufffd\ufffd",
		"a\u009b2J\u0090b":       "a\ufffd2J\ufffdb",
		"a\x9bb":                 "a\ufffdb", // not UTF-8
		"a\nb\tc\rd\u0085e":      "a b c d e",
		"a\u2028b\u2029c":        "a b c",
		"a\u202eb\u2066c\u061cd": "a\ufffdb\ufffdc\ufffdd",
		"a\u200bb\u200cc\ufeffd": "a\ufffdb\ufffdc\ufffdd",
	} {
		if got := cleanText(in); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanLines("a\r\n\x1bb\n"); got != "a \n\ufffdb\n" {
		t.Errorf("cleanLines = %q", got)
	}
	for _, s := range []string{"", "plain", "Zoë Ångström", "e\u0301", "日本語 テスト", "👩\u200d💻 ❤\ufe0f 🇯🇵 👍🏽", "a\u00a0b — “c” │ ✓"} {
		if got := cleanText(s); got != s {
			t.Errorf("cleanText(%q) = %q, want it unchanged", s, got)
		}
	}
}

func TestParseLogC1(t *testing.T) {
	got := parseLog("\u009b31mred\u009b0m \u0090x\u0085 é日本👩\u200d💻 a\u202eb\x9b")
	if len(got) != 1 || got[0].text != "red x é日本👩\u200d💻 a\ufffdb\ufffd" {
		t.Fatalf("%+v", got)
	}
}
