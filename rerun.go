package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// send makes a REST request that returns no content worth reading, such as
// a re-run, and reports any non-2xx response as an error.
func (g *github) send(ctx context.Context, method, path string) error {
	if err := g.checkLimit(time.Now()); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := g.noteLimit(resp); err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s", method, path, apiMessage(resp))
	}
	return nil
}

// rerunPlan is a confirmed-before-sent re-run: what it will do, in words,
// and the requests that do it.
type rerunPlan struct {
	desc  string
	paths []string // POSTed in order
}

// planRerun works out how to re-run check c of repo: a single Actions job
// when c is one, else the failed jobs of a failed workflow run, or all of a
// run that ended otherwise (cancelled, say).
func planRerun(repo string, c Check) (rerunPlan, error) {
	base := "/repos/" + repo + "/actions"
	switch st := c.State(); {
	case c.RunID == 0:
		return rerunPlan{}, fmt.Errorf("%s isn't a GitHub Actions check, so it can't be re-run from here", c.Name)
	case st == stateRunning:
		return rerunPlan{}, fmt.Errorf("%s is still running", c.Name)
	case c.JobID != 0:
		return rerunPlan{"re-run job " + c.Name, []string{fmt.Sprintf("%s/jobs/%d/rerun", base, c.JobID)}}, nil
	case st == stateFailed:
		return rerunPlan{"re-run the failed jobs of " + c.Name, []string{fmt.Sprintf("%s/runs/%d/rerun-failed-jobs", base, c.RunID)}}, nil
	}
	return rerunPlan{"re-run all of " + c.Name, []string{fmt.Sprintf("%s/runs/%d/rerun", base, c.RunID)}}, nil
}

// planRerunFailed re-runs the failed jobs of every failed Actions run of s.
func planRerunFailed(s RepoStatus) (rerunPlan, error) {
	var names, paths []string
	seen := map[int64]bool{}
	for _, c := range s.Checks {
		if c.State() != stateFailed || c.RunID == 0 || seen[c.RunID] {
			continue
		}
		seen[c.RunID] = true
		names = append(names, c.Name)
		paths = append(paths, fmt.Sprintf("/repos/%s/actions/runs/%d/rerun-failed-jobs", s.Name, c.RunID))
	}
	if len(paths) == 0 {
		return rerunPlan{}, fmt.Errorf("%s has no failed GitHub Actions runs to re-run", s.Label())
	}
	return rerunPlan{fmt.Sprintf("re-run the failed jobs of %s in %s", strings.Join(names, ", "), s.Label()), paths}, nil
}

// do sends every request in the plan, reporting all that fail.
func (p rerunPlan) do(ctx context.Context, g *github) error {
	var errs []error
	for _, path := range p.paths {
		if err := g.send(ctx, http.MethodPost, path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
