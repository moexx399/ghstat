package main

import (
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// exitCode ends ghstat with that status and no message: the output already
// says what happened.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Exit statuses for --exit-status, as `gh pr checks` uses them.
const (
	exitFailed  exitCode = 1 // a check failed or a repo could not be read
	exitPending exitCode = 8 // nothing failed, but checks are still running
)

func (s state) String() string {
	return map[state]string{statePassed: "passed", stateFailed: "failed", stateSkipped: "skipped", stateRunning: "running", stateUnknown: "unknown"}[s]
}

// overall is the state of a set of repos for --exit-status: failed if any
// check failed or any repo could not be read, else running if any check is
// still running, else passed.
func overall(statuses []RepoStatus) state {
	w := statePassed
	for _, s := range statuses {
		if len(s.Checks) == 0 && len(s.Errors) > 0 {
			return stateFailed
		}
		for _, c := range s.Checks {
			switch c.State() {
			case stateFailed:
				return stateFailed
			case stateRunning:
				w = stateRunning
			}
		}
	}
	return w
}

// statusExit is the --exit-status result for statuses (nil when all passed).
func statusExit(statuses []RepoStatus) error {
	switch overall(statuses) {
	case stateFailed:
		return exitFailed
	case stateRunning:
		return exitPending
	}
	return nil
}

type (
	jsonList struct {
		State  string     `json:"state"` // passed, running or failed, as --exit-status
		Counts jsonCounts `json:"counts"`
		Repos  []jsonRepo `json:"repos"`
	}
	jsonCounts struct {
		Passed      int `json:"passed"`
		Failed      int `json:"failed"`
		Running     int `json:"running"`
		Other       int `json:"other"`
		Unreachable int `json:"unreachable"` // repos that could not be read
	}
	jsonRepo struct {
		Repo          string      `json:"repo"`
		Branch        string      `json:"branch"`
		DefaultBranch bool        `json:"default_branch"`
		SHA           string      `json:"sha,omitempty"`
		State         string      `json:"state"` // the worst check's state
		Counts        jsonCounts  `json:"counts"`
		Checks        []jsonCheck `json:"checks"`
		Errors        []string    `json:"errors"`
		URL           string      `json:"url"`
	}
	jsonCheck struct {
		Name       string     `json:"name"`
		Source     string     `json:"source"` // actions or commit
		State      string     `json:"state"`
		Status     string     `json:"status"`
		Conclusion string     `json:"conclusion"`
		URL        string     `json:"url,omitempty"`
		Updated    *time.Time `json:"updated_at,omitempty"`
	}
)

// writeListJSON prints statuses as JSON for scripts.
func writeListJSON(w io.Writer, statuses []RepoStatus, apiBase string) error {
	out := jsonList{State: overall(statuses).String(), Repos: []jsonRepo{}}
	for _, s := range statuses {
		c := s.Counts()
		r := jsonRepo{
			Repo: s.Name, Branch: s.Branch, DefaultBranch: s.DefaultBranch, SHA: s.SHA,
			State:  s.Worst().String(),
			Counts: jsonCounts{Passed: c.Passed, Failed: c.Failed, Running: c.Running, Other: c.Other},
			Checks: []jsonCheck{}, Errors: append([]string{}, s.Errors...),
		}
		if s.Branch != "" {
			r.URL = s.URL(apiBase)
		}
		if len(s.Checks) == 0 && len(s.Errors) > 0 {
			r.State, r.Counts.Unreachable = "unreachable", 1
		}
		for _, ch := range s.Checks {
			j := jsonCheck{Name: ch.Name, Source: map[string]string{SourceActions: "actions", SourceCommit: "commit"}[ch.Source],
				State: ch.State().String(), Status: ch.Status, Conclusion: ch.Conclusion, URL: ch.URL}
			if !ch.Updated.IsZero() {
				j.Updated = &ch.Updated
			}
			r.Checks = append(r.Checks, j)
		}
		out.Counts.Passed += r.Counts.Passed
		out.Counts.Failed += r.Counts.Failed
		out.Counts.Running += r.Counts.Running
		out.Counts.Other += r.Counts.Other
		out.Counts.Unreachable += r.Counts.Unreachable
		out.Repos = append(out.Repos, r)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
