package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// useFake points run at the fake GitHub with a repos file holding lines.
func useFake(t *testing.T, lines ...string) string {
	t.Helper()
	srv := fakeGitHub(t)
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("XDG_CACHE_HOME", t.TempDir()) // badge cache written by list
	t.Setenv("HOME", t.TempDir())
	conf := filepath.Join(t.TempDir(), "repos.conf")
	if err := os.WriteFile(conf, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return conf
}

func TestListJSON(t *testing.T) {
	conf := useFake(t, "acme/api", "acme/gone")
	var out, errOut strings.Builder
	if err := run([]string{"list", "--json", "--config", conf}, &out, &errOut); err != nil {
		t.Fatal(err, errOut.String())
	}
	var got jsonList
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("%v:\n%s", err, out.String())
	}
	if got.State != "failed" || got.Counts != (jsonCounts{Passed: 2, Failed: 1, Running: 2, Unreachable: 1}) || len(got.Repos) != 2 {
		t.Fatalf("summary %+v", got)
	}
	api, gone := got.Repos[0], got.Repos[1]
	if api.Repo != "acme/api" || api.Branch != "trunk" || !api.DefaultBranch || api.SHA != "0123456789abcdef" || api.State != "failed" || len(api.Checks) != 5 || len(api.Errors) != 0 {
		t.Fatalf("api %+v", api)
	}
	if c := api.Checks[0]; c.Name != "build" || c.Source != "actions" || c.State != "failed" || c.Conclusion != "failure" || c.URL == "" || c.Updated == nil {
		t.Fatalf("build %+v", c)
	}
	if c := api.Checks[3]; c.Name != "sonar" || c.Source != "commit" || c.State != "running" {
		t.Fatalf("sonar %+v", c)
	}
	if gone.State != "unreachable" || len(gone.Errors) != 1 || gone.Checks == nil {
		t.Fatalf("gone %+v", gone)
	}
}

func TestListExitStatus(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  error
	}{
		{"failing check", []string{"acme/api"}, exitFailed},
		{"unreachable repo", []string{"acme/gone"}, exitFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := useFake(t, tc.lines...)
			var out, errOut strings.Builder
			err := run([]string{"list", "--exit-status", "--config", conf}, &out, &errOut)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if !strings.Contains(out.String(), "Legend") {
				t.Fatalf("list not printed:\n%s", out.String())
			}
		})
	}
	// Without --exit-status a failing check is still a successful run.
	conf := useFake(t, "acme/api")
	var out, errOut strings.Builder
	if err := run([]string{"list", "--config", conf}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
}

func TestOverall(t *testing.T) {
	check := func(conclusion, status string) Check { return Check{Status: status, Conclusion: conclusion} }
	for _, tc := range []struct {
		statuses []RepoStatus
		want     state
		exit     error
	}{
		{[]RepoStatus{{Checks: []Check{check("success", "completed"), check("skipped", "completed")}}}, statePassed, nil},
		{[]RepoStatus{{Checks: []Check{check("success", "completed")}}, {Checks: []Check{check("", "in_progress")}}}, stateRunning, exitPending},
		{[]RepoStatus{{Checks: []Check{check("", "queued"), check("failure", "completed")}}}, stateFailed, exitFailed},
		{[]RepoStatus{{Errors: []string{"404"}}}, stateFailed, exitFailed},
		{[]RepoStatus{{}}, statePassed, nil}, // no runs at all
	} {
		if got := overall(tc.statuses); got != tc.want {
			t.Errorf("%+v: %v, want %v", tc.statuses, got, tc.want)
		}
		if err := statusExit(tc.statuses); err != tc.exit {
			t.Errorf("%+v: exit %v, want %v", tc.statuses, err, tc.exit)
		}
	}
}
