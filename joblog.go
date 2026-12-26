package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// jobLog is the part of an Actions job's log worth reading: the step that
// failed (or the job's last) and the end of its output.
type jobLog struct {
	Job, URL string
	State    state  // the job's
	Step     string // the failed step, if any
	Lines    []string
	Note     string // why there is no log, e.g. still running
}

type jobStep struct {
	Name, Status, Conclusion string
	Number                   int
	StartedAt                *time.Time `json:"started_at"`
	CompletedAt              *time.Time `json:"completed_at"`
}

type actionsJob struct {
	ID                       int64
	Name, Status, Conclusion string
	HTMLURL                  string `json:"html_url"`
	Steps                    []jobStep
}

// maxLogBytes bounds how much of a job's log is read; the end is kept.
const maxLogBytes = 8 << 20

// jobLog reads the log of check c of repo: its own job for an Actions
// check run, or the first failed job of an Actions workflow run (else its
// first job).
func (g *github) jobLog(ctx context.Context, repo string, c Check) (jobLog, error) {
	if c.RunID == 0 {
		return jobLog{}, fmt.Errorf("%s isn't a GitHub Actions check, so its log isn't on GitHub; press o to open it", c.Name)
	}
	var job actionsJob
	if c.JobID != 0 {
		if _, err := g.get(ctx, fmt.Sprintf("/repos/%s/actions/jobs/%d", repo, c.JobID), &job); err != nil {
			return jobLog{}, err
		}
	} else {
		var page struct{ Jobs []actionsJob }
		if _, err := g.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=latest&per_page=100", repo, c.RunID), &page); err != nil {
			return jobLog{}, err
		}
		if len(page.Jobs) == 0 {
			return jobLog{Job: c.Name, URL: c.URL, State: c.State(), Note: "This run has no jobs."}, nil
		}
		job = page.Jobs[0]
		for _, j := range page.Jobs {
			if (Check{Conclusion: j.Conclusion}).State() == stateFailed {
				job = j
				break
			}
		}
	}
	l := jobLog{Job: cleanText(job.Name), URL: job.HTMLURL, State: Check{Status: job.Status, Conclusion: job.Conclusion}.State()}
	var failed *jobStep
	for i, s := range job.Steps {
		if (Check{Conclusion: s.Conclusion}).State() == stateFailed {
			failed = &job.Steps[i]
			l.Step = cleanText(s.Name)
			break
		}
	}
	if job.Status != "completed" {
		l.Note = "The job is still running; GitHub makes its log available once it finishes."
		return l, nil
	}
	text, err := g.raw(ctx, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, job.ID))
	if err != nil {
		return l, err
	}
	for _, line := range stepLines(parseLog(text), failed) {
		if line.text != "##[endgroup]" {
			l.Lines = append(l.Lines, line.text)
		}
	}
	return l, nil
}

// raw reads the text at path, following GitHub's redirect to log storage
// (Go drops the Authorization header when the redirect leaves the API host).
func (g *github) raw(ctx context.Context, path string) (string, error) {
	if err := g.checkLimit(time.Now()); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	client := *g.http
	client.Timeout = time.Minute // logs can be large
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := g.noteLimit(resp); err != nil {
		return "", err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return "", errors.New("the log has expired or isn't available")
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("GET %s: %s", path, apiMessage(resp))
	}
	// Keep the end of very long logs: that is where failures are.
	var tail []byte
	buf := make([]byte, 1<<20)
	for {
		n, err := resp.Body.Read(buf)
		tail = append(tail, buf[:n]...)
		if len(tail) > maxLogBytes {
			tail = append([]byte(nil), tail[len(tail)-maxLogBytes:]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return string(tail), nil
}

var (
	logTimestamp = regexp.MustCompile(`^\x{FEFF}?(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z) ?`)
	ansiEscape   = regexp.MustCompile(`(?:\x1b\[|\x{9b})[0-9;?]*[ -/]*[@-~]|\x1b[@-Z\\-_]`)
)

// logLine is a line of a job log and when it was written.
type logLine struct {
	at   time.Time
	text string
}

// parseLog splits a job log into lines, taking off each one's timestamp
// (a line without one shares the previous line's) and any terminal escape
// sequences or other control characters, so it is safe to draw in the TUI.
func parseLog(text string) []logLine {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var lines []logLine
	var at time.Time
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if m := logTimestamp.FindStringSubmatch(line); m != nil {
			if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
				at = t
			}
			line = line[len(m[0]):]
		}
		line = ansiEscape.ReplaceAllString(line, "")
		line = strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case r < 0x20 || r >= 0x7f && r <= 0x9f || r == 0xFEFF:
				return -1
			}
			return r
		}, line)
		line = cleanText(line) // bidirectional and zero-width characters
		lines = append(lines, logLine{at, line})
	}
	return lines
}

// stepLines is the part of a job's log written by the failed step, or the
// whole log when there is no step or none of the log falls in its time.
//
// Step times are only to the second, so the lines written in the step's
// seconds can include the end of the step before and the start of the one
// after. The step's own output starts at its "##[group]Run …" header and,
// as it failed, ends with its last ##[error] line.
func stepLines(lines []logLine, step *jobStep) []logLine {
	if step == nil || step.StartedAt == nil || step.CompletedAt == nil {
		return lines
	}
	from, to := step.StartedAt.Truncate(time.Second), step.CompletedAt.Truncate(time.Second).Add(time.Second)
	var out []logLine
	for _, l := range lines {
		if !l.at.Before(from) && l.at.Before(to) {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return lines
	}
	for i, l := range out {
		if strings.HasPrefix(l.text, "##[group]") {
			out = out[i:]
			break
		}
	}
	for i := len(out) - 1; i > 0; i-- {
		if strings.HasPrefix(out[i].text, "##[error]") {
			return out[:i+1]
		}
	}
	return out
}
