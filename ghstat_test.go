package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub serves the endpoints ghstat reads for two repos:
// acme/api (default branch "trunk", a failing workflow, a paginated set of
// check runs and an external status) and acme/gone (404).
var lookups atomic.Int32 // per-workflow run lookups served by fakeGitHub

// restHeads counts REST reads of a branch head, its check runs or statuses,
// which the GraphQL rollup replaces; rollupDown makes that rollup fail.
var (
	restHeads  atomic.Int32
	rollupDown atomic.Bool
	reruns     = make(chan string, 10) // re-run requests served by fakeGitHub
)

func fakeGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	ts := func(min int) string {
		return time.Now().Add(-time.Duration(min) * time.Minute).UTC().Format(time.RFC3339)
	}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("GET /repos/acme/api", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		reply(w, map[string]any{"default_branch": "trunk"})
	})
	mux.HandleFunc("GET /repos/acme/api/actions/workflows", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"workflows": []map[string]any{
			{"id": 1, "name": "build", "state": "active"},
			{"id": 2, "name": "lint", "state": "active"},
			{"id": 3, "name": "nightly", "state": "active"},
			{"id": 4, "name": "old-deploy", "state": "deleted"},
			{"id": 5, "name": "release", "state": "active"},
			{"id": 6, "name": "paused", "state": "disabled_manually"},
		}})
	})
	mux.HandleFunc("GET /repos/acme/api/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("branch") != "trunk" {
			t.Errorf("runs branch = %q", r.URL.Query().Get("branch"))
		}
		// Newest first. build ran twice, and was renamed in between.
		reply(w, map[string]any{"workflow_runs": []map[string]any{
			{"id": 2, "workflow_id": 1, "name": "build", "status": "completed", "conclusion": "failure", "html_url": "https://github.com/acme/api/actions/runs/2", "updated_at": ts(3)},
			{"id": 3, "workflow_id": 2, "name": "lint", "status": "in_progress", "conclusion": nil, "html_url": "u", "updated_at": ts(1)},
			{"workflow_id": 4, "name": "old-deploy", "status": "completed", "conclusion": "failure", "html_url": "stale", "updated_at": ts(30)},
			{"workflow_id": 6, "name": "paused", "status": "completed", "conclusion": "failure", "html_url": "stale", "updated_at": ts(40)},
			{"workflow_id": 1, "name": "build-old-name", "status": "completed", "conclusion": "success", "html_url": "old", "updated_at": ts(60)},
		}})
	})
	// Workflows missing from the recent runs are looked up one by one: nightly
	// last ran long ago; release never ran on the branch.
	mux.HandleFunc("GET /repos/acme/api/actions/workflows/{id}/runs", func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		var runs []map[string]any
		switch r.PathValue("id") {
		case "3":
			runs = []map[string]any{{"id": 1, "workflow_id": 3, "name": "nightly", "status": "completed", "conclusion": "success", "html_url": "n", "updated_at": ts(20000)}}
		case "5":
		default:
			t.Errorf("unexpected lookup of workflow %s", r.PathValue("id"))
		}
		reply(w, map[string]any{"workflow_runs": runs})
	})
	mux.HandleFunc("GET /repos/acme/api/commits/trunk", func(w http.ResponseWriter, r *http.Request) {
		restHeads.Add(1)
		reply(w, map[string]any{"sha": "0123456789abcdef"})
	})
	mux.HandleFunc("GET /repos/acme/api/commits/0123456789abcdef/check-runs", func(w http.ResponseWriter, r *http.Request) {
		restHeads.Add(1)
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=2>; rel="next", <x>; rel="last"`, r.Host, r.URL.Path))
			reply(w, map[string]any{"check_runs": []map[string]any{
				{"name": "test", "status": "completed", "conclusion": "failure", "html_url": "old-test", "started_at": ts(30), "completed_at": ts(25)},
			}})
			return
		}
		reply(w, map[string]any{"check_runs": []map[string]any{
			{"name": "test", "status": "completed", "conclusion": "success", "html_url": "new-test", "details_url": "https://github.com/acme/api/actions/runs/77/job/88", "started_at": ts(10), "completed_at": ts(5)},
		}})
	})
	mux.HandleFunc("GET /repos/acme/api/commits/0123456789abcdef/status", func(w http.ResponseWriter, r *http.Request) {
		restHeads.Add(1)
		reply(w, map[string]any{"statuses": []map[string]any{
			{"context": "sonar", "state": "pending", "target_url": "https://sonar", "updated_at": ts(2)},
		}})
	})
	// Jobs and their logs: job 88 failed at "Run go test"; its log is
	// served through a redirect to storage, as GitHub does.
	job88 := map[string]any{"id": 88, "name": "unit", "status": "completed", "conclusion": "failure", "html_url": "https://github.com/acme/api/actions/runs/2/job/88",
		"steps": []map[string]any{
			// Step names are the workflow's own; the log shows the command.
			{"name": "Set up job", "status": "completed", "conclusion": "success", "number": 1, "started_at": "2026-01-01T00:00:00Z", "completed_at": "2026-01-01T00:00:01Z"},
			{"name": "Run tests", "status": "completed", "conclusion": "failure", "number": 2, "started_at": "2026-01-01T00:00:02Z", "completed_at": "2026-01-01T00:00:04Z"},
			{"name": "Never", "status": "completed", "conclusion": "skipped", "number": 3, "started_at": nil, "completed_at": nil},
			{"name": "Complete job", "status": "completed", "conclusion": "success", "number": 4, "started_at": "2026-01-01T00:00:05Z", "completed_at": "2026-01-01T00:00:05Z"},
		}}
	mux.HandleFunc("GET /repos/acme/api/actions/jobs/88", func(w http.ResponseWriter, r *http.Request) { reply(w, job88) })
	mux.HandleFunc("GET /repos/acme/api/actions/runs/2/jobs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"jobs": []map[string]any{{"id": 87, "name": "lint", "status": "completed", "conclusion": "success"}, job88}})
	})
	mux.HandleFunc("GET /repos/acme/api/actions/jobs/88/logs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/storage/88.log?sig=x", http.StatusFound)
	})
	mux.HandleFunc("GET /storage/88.log", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "\ufeff2026-01-01T00:00:00.0000000Z ##[group]Set up job\r\n"+
			"2026-01-01T00:00:01.0000000Z Runner\n"+
			"2026-01-01T00:00:01.0000000Z ##[endgroup]\n"+
			"2026-01-01T00:00:02.0000000Z ##[group]Run go test ./...\n"+
			"2026-01-01T00:00:02.0000000Z go test ./...\n"+
			"2026-01-01T00:00:02.0000000Z ##[endgroup]\n"+
			"2026-01-01T00:00:03.0000000Z \x1b[31m--- FAIL: TestThing\x1b[0m	check.go:1\n"+
			"2026-01-01T00:00:04.0000000Z ##[error]Process completed with exit code 1.\n"+
			"2026-01-01T00:00:05.0000000Z Cleaning up orphan processes\n")
	})
	// Re-runs: record what was asked for.
	mux.HandleFunc("POST /repos/acme/api/actions/{kind}/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		reruns <- r.PathValue("kind") + "/" + r.PathValue("id") + "/" + r.PathValue("action")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /repos/acme/gone", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	// Open PR counts: acme/api has 3 open PRs, 1 updated recently; acme/gone
	// cannot be searched.
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables map[string]string
		}
		json.NewDecoder(r.Body).Decode(&req)
		data, errs := map[string]any{}, []map[string]any{}
		if strings.Contains(req.Query, "statusCheckRollup") {
			if rollupDown.Load() || r.Header.Get("Authorization") != "Bearer test-token" {
				http.Error(w, `{"message":"Bad gateway"}`, http.StatusBadGateway)
				return
			}
			// The same head and checks the REST endpoints above serve.
			commit := map[string]any{"oid": "0123456789abcdef", "statusCheckRollup": map[string]any{"contexts": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []map[string]any{
					{"__typename": "CheckRun", "name": "test", "status": "COMPLETED", "conclusion": "FAILURE", "url": "old-test", "startedAt": ts(30), "completedAt": ts(25)},
					{"__typename": "CheckRun", "name": "test", "status": "COMPLETED", "conclusion": "SUCCESS", "url": "new-test", "detailsUrl": "https://github.com/acme/api/actions/runs/77/job/88", "startedAt": ts(10), "completedAt": ts(5)},
					{"__typename": "StatusContext", "context": "sonar", "state": "PENDING", "targetUrl": "https://sonar", "createdAt": ts(2)},
					{"__typename": "StatusContext", "context": "pr-only", "state": "EXPECTED"},
				},
			}}}
			for k, v := range req.Variables {
				if !strings.HasPrefix(k, "o") {
					continue
				}
				i := k[1:]
				alias, name := "r"+i, v+"/"+req.Variables["n"+i]
				if !strings.Contains(req.Query, alias+": repository(owner: $o"+i+", name: $n"+i+")") {
					t.Errorf("query %q lacks %s", req.Query, alias)
				}
				switch branch, hasBranch := req.Variables["b"+i]; {
				case name != "acme/api":
					data[alias] = nil
					errs = append(errs, map[string]any{"path": []string{alias}, "message": "Could not resolve to a Repository with the name '" + name + "'."})
				case !hasBranch:
					data[alias] = map[string]any{"defaultBranchRef": map[string]any{"name": "trunk", "target": commit}}
				case branch == "refs/heads/partial":
					data[alias] = map[string]any{"ref": map[string]any{"name": "partial", "target": map[string]any{"oid": "0123456789abcdef", "statusCheckRollup": nil}}}
					errs = append(errs, map[string]any{"path": []string{alias, "ref", "target", "statusCheckRollup"}, "message": "Resource not accessible by personal access token"})
				case branch == "refs/heads/trunk":
					data[alias] = map[string]any{"ref": map[string]any{"name": "trunk", "target": commit}}
				default:
					data[alias] = map[string]any{"ref": nil}
				}
			}
			reply(w, map[string]any{"data": data, "errors": errs})
			return
		}
		for k, q := range req.Variables {
			alias := "r" + strings.TrimPrefix(k, "q")
			if !strings.Contains(req.Query, alias+": search(query: $"+k+", type: ISSUE)") {
				t.Errorf("query %q lacks %s", req.Query, alias)
			}
			switch {
			case strings.Contains(q, "repo:acme/gone"):
				data[alias] = nil
				errs = append(errs, map[string]any{"path": []string{alias}, "message": "cannot be searched"})
			case strings.Contains(q, "updated:>="):
				data[alias] = map[string]int{"issueCount": 1}
			default:
				data[alias] = map[string]int{"issueCount": 3}
			}
		}
		reply(w, map[string]any{"data": data, "errors": errs})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenPRs(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	repos := []Repo{{Name: "acme/api"}, {Name: "acme/api", Branch: "release"}, {Name: "acme/gone"}}
	counts, err := gh.openPRs(context.Background(), repos, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 2 || counts[0] != (PRCount{Repo: "acme/api", Open: 3}) || counts[1].Err != "cannot be searched" {
		t.Fatalf("counts %+v", counts)
	}
	if got := renderPRBadge(counts); got != "#[fg=#6c7086]PR #[fg=#89b4fa]3 #[fg=#9399b2]⚠ 1#[fg=default]" {
		t.Fatalf("badge %q", got)
	}
	recent, err := gh.openPRs(context.Background(), repos[:1], time.Now().Add(-7*24*time.Hour))
	if err != nil || recent[0].Open != 1 {
		t.Fatalf("since: %+v %v", recent, err)
	}
	if got := renderPRBadge([]PRCount{{Repo: "a/b"}}); got != "#[fg=#6c7086]PR #[fg=#6c7086]0#[fg=default]" {
		t.Fatalf("zero badge %q", got)
	}
	if (&github{base: "https://ghe.example.com/api/v3"}).graphqlURL() != "https://ghe.example.com/api/graphql" {
		t.Fatal("GHES GraphQL URL")
	}
}

func TestParseSince(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "36h": 36 * time.Hour, "7d": 7 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := parseSince(in); err != nil || got != want {
			t.Errorf("parseSince(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"7", "d", "-3d", "1.5d", "7days", "0w"} {
		if _, err := parseSince(in); err == nil {
			t.Errorf("parseSince(%q) succeeded", in)
		}
	}
}

func TestBadgeArgs(t *testing.T) {
	var out, errOut strings.Builder
	if err := run([]string{"badge", "issues"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "want ci or prs") {
		t.Fatalf("unknown kind: %v", err)
	}
	if err := run([]string{"badge", "--since", "7d"}, &out, &errOut); err == nil {
		t.Fatal("--since should only apply to the prs badge")
	}
	if err := run([]string{"badge", "prs", "--since", "soon"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "invalid --since") {
		t.Fatalf("bad since: %v", err)
	}
}

func TestFetchAll(t *testing.T) {
	// The same results whether heads and checks come from the GraphQL
	// rollup or, when it fails, over REST.
	for _, down := range []bool{false, true} {
		t.Run(map[bool]string{false: "rollup", true: "REST"}[down], func(t *testing.T) {
			rollupDown.Store(down)
			defer rollupDown.Store(false)
			testFetchAll(t)
		})
	}
}

func TestRollupBranches(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	heads, err := gh.commitHeads(context.Background(), []Repo{{Name: "acme/api", Branch: "trunk"}, {Name: "acme/api", Branch: "nope"}, {Name: "acme/gone"}, {Name: "acme/api", Branch: "partial"}})
	if err != nil {
		t.Fatal(err)
	}
	if h := heads[0]; h.branch != "trunk" || h.isDefault || h.sha != "0123456789abcdef" || !h.complete || len(h.checks) != 2 || h.err != "" {
		t.Fatalf("named branch: %+v", h)
	}
	if h := heads[1]; !strings.Contains(h.err, `no branch "nope"`) {
		t.Fatalf("missing branch: %+v", h)
	}
	if h := heads[2]; !strings.Contains(h.err, "Could not resolve") {
		t.Fatalf("missing repo: %+v", h)
	}
	// Checks the token can't read through GraphQL are left to REST.
	if h := heads[3]; h.err != "" || h.complete || h.sha == "" {
		t.Fatalf("partial error: %+v", h)
	}
}

func TestLatestContexts(t *testing.T) {
	at := func(m int) *time.Time { t := time.Date(2026, 1, 1, 0, m, 0, 0, time.UTC); return &t }
	got := latestContexts([]rollupContext{
		{Typename: "CheckRun", Name: "build", Status: "IN_PROGRESS", StartedAt: at(5)},
		{Typename: "CheckRun", Name: "build", Status: "COMPLETED", Conclusion: "TIMED_OUT", StartedAt: at(1), CompletedAt: at(3)},
		{Typename: "CheckRun", Name: "lint", Status: "COMPLETED", Conclusion: "STARTUP_FAILURE", StartedAt: at(1), CompletedAt: at(2)},
		{Typename: "StatusContext", Context: "ci/azure", State: "ERROR", CreatedAt: *at(4)},
		{Typename: "StatusContext", Context: "required", State: "EXPECTED"},
	})
	sortChecks(got)
	var states []string
	for _, c := range got {
		states = append(states, fmt.Sprintf("%s:%s/%s:%v", c.Name, c.Status, c.Conclusion, c.State()))
	}
	want := []string{
		fmt.Sprintf("build:in_progress/:%v", stateRunning), // the latest started wins
		fmt.Sprintf("ci/azure:error/error:%v", stateFailed),
		fmt.Sprintf("lint:completed/startup_failure:%v", stateFailed),
	} // expected (never reported) statuses are left out, as over REST
	if strings.Join(states, " ") != strings.Join(want, " ") {
		t.Fatalf("got  %v\nwant %v", states, want)
	}
}

func testFetchAll(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	readBefore := restHeads.Load()
	got := gh.fetchAll(context.Background(), []Repo{{Name: "acme/api"}, {Name: "acme/gone"}})
	if read, down := restHeads.Load()-readBefore, rollupDown.Load(); down != (read > 0) {
		t.Fatalf("rollup down %v, but %d REST reads of heads and checks", down, read)
	}

	api := got[0]
	if api.Branch != "trunk" || !api.DefaultBranch || api.SHA != "0123456789abcdef" || len(api.Errors) != 0 {
		t.Fatalf("api: %+v", api)
	}
	var names []string
	for _, c := range api.Checks {
		names = append(names, fmt.Sprintf("%s:%s:%v", c.Source, c.Name, c.State()))
	}
	want := []string{
		fmt.Sprintf("A:build:%v", stateFailed),   // the newest run wins, under the current name
		fmt.Sprintf("A:lint:%v", stateRunning),   //
		fmt.Sprintf("A:nightly:%v", statePassed), // not among recent runs; looked up
		fmt.Sprintf("C:sonar:%v", stateRunning),  // commit status
		fmt.Sprintf("C:test:%v", statePassed),    // latest check run, from page 2
	} // deleted and disabled workflows, and ones never run on the branch, are left out
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("checks %v\nwant   %v", names, want)
	}
	if c := api.Counts(); c != (Counts{Passed: 2, Failed: 1, Running: 2}) {
		t.Fatalf("counts %+v", c)
	}
	// Lookups of older workflows are remembered across refreshes.
	before := lookups.Load()
	if again := gh.fetchRepo(context.Background(), Repo{Name: "acme/api"}); len(again.Checks) != len(api.Checks) || lookups.Load() != before {
		t.Fatalf("refetch: %d checks, %d new lookups", len(again.Checks), lookups.Load()-before)
	}
	if got[1].Label() != "gone" || len(got[1].Checks) != 0 || !strings.Contains(got[1].Errors[0], map[bool]string{false: "Could not resolve", true: "404"}[rollupDown.Load()]) {
		t.Fatalf("gone: %+v", got[1])
	}

	// A bad token is reported, not hidden.
	bad := (&github{base: srv.URL, token: "nope", http: srv.Client()}).fetchRepo(context.Background(), Repo{Name: "acme/api"})
	if len(bad.Errors) != 1 || !strings.Contains(bad.Errors[0], "Bad credentials") {
		t.Fatalf("bad token: %+v", bad)
	}
}

func TestRenderListAndBadge(t *testing.T) {
	srv := fakeGitHub(t)
	gh := &github{base: srv.URL, token: "test-token", http: srv.Client()}
	statuses := gh.fetchAll(context.Background(), []Repo{{Name: "acme/api"}, {Name: "acme/gone", Branch: "release/1"}})

	list := renderList(statuses, 40)
	for _, s := range []string{"Legend: A=latest run of each workflow", "api", "A✗ build", "C✓ test", "gone (release/1)", "⚠  could not fetch"} {
		if !strings.Contains(list, s) {
			t.Errorf("list missing %q:\n%s", s, list)
		}
	}
	// Wrapped under the label column at width 40.
	if lines := strings.Split(strings.TrimSpace(list), "\n"); len(lines) < 4 || !strings.HasPrefix(lines[2], strings.Repeat(" ", 10)) {
		t.Errorf("list not wrapped:\n%s", list)
	}

	want := "#[fg=#6c7086]GH #[fg=#f38ba8]✗ 1 #[fg=#f9e2af]⟳ 2 #[fg=#9399b2]⚠ 1 #[fg=#a6e3a1]✓ 2#[fg=default]"
	if got := renderBadge(statuses); got != want {
		t.Fatalf("badge\n got %q\nwant %q", got, want)
	}
	if got := renderBadge(statuses[:0]); got != "#[fg=#6c7086]GH #[fg=#a6e3a1]✓ ok#[fg=default]" {
		t.Fatalf("empty badge %q", got)
	}
}

func TestLoadRepos(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos.conf")
	os.WriteFile(path, []byte("# mine\nacme/api\n\nacme/web:develop  # trailing comment\n"), 0o644)
	repos, err := loadRepos(path, "")
	if err != nil || len(repos) != 2 || repos[0] != (Repo{"acme/api", ""}) || repos[1] != (Repo{"acme/web", "develop"}) {
		t.Fatalf("repos %+v, %v", repos, err)
	}
	if repos, _ := loadRepos(path, "hotfix"); repos[0].Branch != "hotfix" || repos[1].Branch != "hotfix" {
		t.Fatalf("branch override: %+v", repos)
	}
	os.WriteFile(path, []byte("not-a-repo\n"), 0o644)
	if _, err := loadRepos(path, ""); err == nil || !strings.Contains(err.Error(), ":1:") {
		t.Fatalf("bad line: %v", err)
	}
	if _, err := loadRepos(filepath.Join(t.TempDir(), "missing"), ""); err == nil || !strings.Contains(err.Error(), "no repos file") {
		t.Fatalf("missing: %v", err)
	}
}

func TestBadgeCache(t *testing.T) {
	c := badgeCache{path: filepath.Join(t.TempDir(), "ghstat", "badge"), ttl: time.Minute}
	now := time.Now()
	if text, fresh := c.read(now); text != "" || fresh {
		t.Fatal("empty cache should be stale")
	}
	if err := c.write("GH ok"); err != nil {
		t.Fatal(err)
	}
	if text, fresh := c.read(now); text != "GH ok" || !fresh {
		t.Fatalf("read %q fresh=%v", text, fresh)
	}
	if _, fresh := c.read(now.Add(2 * time.Minute)); fresh {
		t.Fatal("old cache should be stale")
	}

	unlock, ok := c.lock(now)
	if !ok {
		t.Fatal("first lock failed")
	}
	if _, ok := c.lock(now); ok {
		t.Fatal("second lock should fail while held")
	}
	if _, ok := c.lock(now.Add(refreshTimeout + time.Second)); !ok {
		t.Fatal("abandoned lock should be taken over")
	}
	unlock()
}

func TestStates(t *testing.T) {
	for _, tc := range []struct {
		conclusion, status string
		want               state
	}{
		{"success", "completed", statePassed},
		{"timed_out", "completed", stateFailed},
		{"action_required", "completed", stateFailed},
		{"skipped", "completed", stateSkipped},
		{"", "queued", stateRunning},
		{"pending", "pending", stateRunning}, // commit status
		{"error", "error", stateFailed},      // commit status
		{"", "", stateUnknown},
	} {
		if got := (Check{Conclusion: tc.conclusion, Status: tc.status}).State(); got != tc.want {
			t.Errorf("%s/%s = %v, want %v", tc.conclusion, tc.status, got, tc.want)
		}
	}
}

func TestDefaultConfigPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GHSTAT_CONFIG", "")
	write := func(rel string) string {
		p := filepath.Join(home, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("a/b\n"), 0o644)
		return p
	}
	if got, want := defaultConfigPath(), filepath.Join(home, ".config", "ghstat", "repos.conf"); got != want {
		t.Fatalf("nothing exists: %s, want %s", got, want)
	}
	legacy := write(".config/ghws/repos.conf")
	if got := defaultConfigPath(); got != legacy {
		t.Fatalf("only ghws exists: %s", got)
	}
	dotfiles := write(".config/ghstat/repos.conf")
	if got := defaultConfigPath(); got != dotfiles {
		t.Fatalf("~/.config/ghstat should win: %s", got)
	}
	t.Setenv("GHSTAT_CONFIG", "/elsewhere")
	if got := defaultConfigPath(); got != "/elsewhere" {
		t.Fatalf("GHSTAT_CONFIG: %s", got)
	}
}
