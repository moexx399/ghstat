package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConditionalRequests(t *testing.T) {
	var hits, notModified atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		etag := `"v1-` + r.URL.Query().Get("page") + `"`
		if r.Header.Get("If-None-Match") == etag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/items?page=2>; rel="next"`, r.Host))
		}
		fmt.Fprintf(w, `{"name":"page%s"}`, r.URL.Query().Get("page"))
	}))
	defer srv.Close()
	gh := &github{base: srv.URL, token: "t", http: srv.Client()}

	read := func() []string {
		var names []string
		for next := "/items"; next != ""; {
			var v struct{ Name string }
			var err error
			if next, err = gh.get(context.Background(), next, &v); err != nil {
				t.Fatal(err)
			}
			names = append(names, v.Name)
		}
		return names
	}
	first := read()
	if hits.Load() != 2 || notModified.Load() != 0 {
		t.Fatalf("first read: %d hits, %d not modified", hits.Load(), notModified.Load())
	}
	// A repeat sends If-None-Match and reuses the cached body and next link.
	if again := read(); strings.Join(again, ",") != strings.Join(first, ",") || strings.Join(first, ",") != "page,page2" {
		t.Fatalf("pages %v then %v", first, again)
	}
	if notModified.Load() != 2 {
		t.Fatalf("repeat: %d of 2 requests not modified", notModified.Load())
	}
}

func TestRateLimit(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /primary", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
	})
	mux.HandleFunc("GET /secondary", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "60")
		http.Error(w, `{"message":"You have exceeded a secondary rate limit"}`, http.StatusForbidden)
	})
	mux.HandleFunc("GET /forbidden", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "4000")
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	})
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, `{"message":"slow down"}`, http.StatusTooManyRequests)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	newGH := func() *github { return &github{base: srv.URL, token: "t", http: srv.Client()} }
	ctx := context.Background()
	var v any

	// A 403 that is not a rate limit is an ordinary error.
	gh := newGH()
	if _, err := gh.get(ctx, "/forbidden", &v); err == nil || errors.As(err, new(*RateLimitError)) || !gh.RateLimitedUntil().IsZero() {
		t.Fatalf("plain 403: %v", err)
	}

	// The primary limit lifts at X-RateLimit-Reset; until then requests fail
	// without reaching GitHub.
	_, err := gh.get(ctx, "/primary", &v)
	var rl *RateLimitError
	if !errors.As(err, &rl) || !rl.Until.Equal(reset) || !gh.RateLimitedUntil().Equal(reset) {
		t.Fatalf("primary: %v", err)
	}
	before := hits.Load()
	if _, err := gh.get(ctx, "/forbidden", &v); !errors.As(err, &rl) || hits.Load() != before {
		t.Fatalf("while limited: %v, %d requests", err, hits.Load()-before)
	}
	if err := gh.post(ctx, srv.URL+"/graphql", map[string]any{}, &v); !errors.As(err, &rl) || hits.Load() != before {
		t.Fatalf("GraphQL while limited: %v", err)
	}

	// A secondary limit lifts after Retry-After.
	gh = newGH()
	if _, err := gh.get(ctx, "/secondary", &v); !errors.As(err, &rl) || time.Until(rl.Until) < 55*time.Second || time.Until(rl.Until) > 65*time.Second {
		t.Fatalf("secondary: %v", err)
	}

	// 429 without headers: wait a minute, as GitHub advises.
	gh = newGH()
	if err := gh.post(ctx, srv.URL+"/graphql", map[string]any{}, &v); !errors.As(err, &rl) || time.Until(rl.Until) < 55*time.Second {
		t.Fatalf("429: %v", err)
	}
}

func TestNextRefresh(t *testing.T) {
	now := time.Now()
	if got := nextRefresh(time.Minute, time.Time{}, now); got != time.Minute {
		t.Fatalf("not limited: %v", got)
	}
	if got := nextRefresh(time.Minute, now.Add(-time.Hour), now); got != time.Minute {
		t.Fatalf("limit over: %v", got)
	}
	if got := nextRefresh(time.Minute, now.Add(20*time.Minute), now); got != 20*time.Minute+time.Second {
		t.Fatalf("limited: %v", got)
	}
}
