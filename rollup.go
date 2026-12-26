package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// commitHead is a repo's branch head and the checks GitHub rolls up for it
// (its check runs and commit statuses), read for every repo in one GraphQL
// request instead of four REST requests per repo.
type commitHead struct {
	branch    string
	isDefault bool
	sha       string
	checks    []Check
	// complete is false when the rollup had more contexts than one page or
	// reported an error; the checks are then read over REST instead.
	complete bool
	err      string // the repo or branch could not be read
}

// rollupPage is how many check runs and statuses are read per commit.
const rollupPage = 100

// commitHeads reads every repo's branch head and its check rollup in one
// GraphQL request, in repos order. An error means the request as a whole
// failed (an old GitHub Enterprise Server, say), and callers fall back to
// REST.
func (g *github) commitHeads(ctx context.Context, repos []Repo) ([]commitHead, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	var params, fields []string
	vars := map[string]any{}
	for i, r := range repos {
		owner, name, _ := strings.Cut(r.Name, "/")
		vars[fmt.Sprintf("o%d", i)], vars[fmt.Sprintf("n%d", i)] = owner, name
		params = append(params, fmt.Sprintf("$o%d: String!, $n%[1]d: String!", i))
		head := "defaultBranchRef { name target { ...head } }"
		if r.Branch != "" {
			vars[fmt.Sprintf("b%d", i)] = "refs/heads/" + r.Branch
			params = append(params, fmt.Sprintf("$b%d: String!", i))
			head = fmt.Sprintf("ref(qualifiedName: $b%d) { name target { ...head } }", i)
		}
		fields = append(fields, fmt.Sprintf("r%d: repository(owner: $o%[1]d, name: $n%[1]d) { %s }", i, head))
	}
	query := "query(" + strings.Join(params, ", ") + ") { " + strings.Join(fields, " ") + " }\n" +
		fmt.Sprintf(`fragment head on Commit {
  oid
  statusCheckRollup {
    contexts(first: %d) {
      pageInfo { hasNextPage }
      nodes {
        __typename
        ... on CheckRun { name status conclusion url detailsUrl startedAt completedAt }
        ... on StatusContext { context state targetUrl createdAt }
      }
    }
  }
}`, rollupPage)

	type ref struct {
		Name   string
		Target *struct {
			OID               string
			StatusCheckRollup *struct {
				Contexts struct {
					PageInfo struct{ HasNextPage bool }
					Nodes    []rollupContext
				}
			}
		}
	}
	var resp struct {
		Data map[string]*struct {
			DefaultBranchRef *ref
			Ref              *ref
		}
		Errors []struct {
			Message string
			Path    []any
		}
	}
	if err := g.post(ctx, g.graphqlURL(), map[string]any{"query": query, "variables": vars}, &resp); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		if len(resp.Errors) > 0 {
			return nil, errors.New(cleanText(resp.Errors[0].Message))
		}
		return nil, errors.New("GraphQL: no data")
	}
	errs := map[string]string{}
	for _, e := range resp.Errors {
		if len(e.Path) > 0 {
			if alias, ok := e.Path[0].(string); ok && errs[alias] == "" {
				errs[alias] = e.Message
			}
		}
	}

	heads := make([]commitHead, len(repos))
	for i, r := range repos {
		alias := fmt.Sprintf("r%d", i)
		h := &heads[i]
		repo := resp.Data[alias]
		if repo == nil {
			h.err = cmpOr(errs[alias], r.Name+": not found or no access")
			continue
		}
		head := repo.Ref
		if r.Branch == "" {
			head, h.isDefault = repo.DefaultBranchRef, true
		}
		switch {
		case head == nil && r.Branch != "":
			h.err = fmt.Sprintf("%s: no branch %q", r.Name, r.Branch)
			continue
		case head == nil:
			h.err = r.Name + ": empty repository"
			continue
		case head.Target == nil:
			h.err = r.Name + ": branch head is not a commit"
			continue
		}
		// A partial error inside the repo (say, checks the token can't read)
		// leaves its checks to REST, which reports what went wrong.
		h.branch, h.sha, h.complete = head.Name, head.Target.OID, errs[alias] == ""
		if rollup := head.Target.StatusCheckRollup; rollup != nil {
			h.complete = h.complete && !rollup.Contexts.PageInfo.HasNextPage
			h.checks = latestContexts(rollup.Contexts.Nodes)
		}
	}
	return heads, nil
}

// rollupContext is a check run or commit status in a statusCheckRollup.
type rollupContext struct {
	Typename string `json:"__typename"`
	// CheckRun
	Name, Status, Conclusion, URL, DetailsURL string
	StartedAt, CompletedAt                    *time.Time
	// StatusContext
	Context, State, TargetURL string
	CreatedAt                 time.Time
}

// latestContexts converts rollup contexts to checks, keeping the latest of
// each name as the REST check-runs and status reads do. GraphQL enums are
// upper case; REST's lower-case values are what Check.State knows.
func latestContexts(nodes []rollupContext) []Check {
	checks := map[string]Check{}
	for _, n := range nodes {
		var c Check
		switch n.Typename {
		case "CheckRun":
			c = Check{Name: n.Name, Source: SourceCommit, Status: strings.ToLower(n.Status), Conclusion: strings.ToLower(n.Conclusion), URL: n.URL}.withJob(n.DetailsURL)
			if t := cmpOr(n.CompletedAt, n.StartedAt); t != nil {
				c.Updated = *t
			}
			c.started = c.Updated
			if n.StartedAt != nil {
				c.started = *n.StartedAt
			}
		case "StatusContext":
			state := strings.ToLower(n.State)
			if state == "expected" {
				// Required by branch protection but never reported on this
				// commit (often a pull-request-only check), which REST's
				// combined status leaves out too.
				continue
			}
			c = Check{Name: n.Context, Source: SourceCommit, Status: state, Conclusion: state, URL: n.TargetURL, Updated: n.CreatedAt, started: n.CreatedAt}
		default:
			continue
		}
		if prev, ok := checks[c.Name]; !ok || c.started.After(prev.started) {
			checks[c.Name] = c
		}
	}
	return mapValues(checks)
}
