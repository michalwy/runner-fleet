package github_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func TestLive(t *testing.T) {
	queued := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	answer := func(pattern string, f func(r *http.Request) any) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.URL.Path != "/app/installations/7/access_tokens" {
				t.Errorf("%s %s, but it must only read", r.Method, r.URL)
			}
			_ = json.NewEncoder(w).Encode(f(r))
		})
	}
	answer("/repos/example/app/installation", func(*http.Request) any { return map[string]any{"id": 7} })
	answer("/app/installations/7/access_tokens", func(*http.Request) any {
		return map[string]any{"token": "installation", "expires_at": time.Now().Add(time.Hour)}
	})
	answer("/repos/example/app/actions/runs", func(r *http.Request) any {
		runs := []any{map[string]any{"id": 1}} // in both answers
		if r.FormValue("status") == "in_progress" {
			runs = append(runs, map[string]any{"id": 2})
		}
		return map[string]any{"workflow_runs": runs}
	})
	job := func(id int, status, label string) any {
		return map[string]any{"id": id, "name": fmt.Sprintf("job-%d", id), "status": status, "labels": []string{"other", label}, "created_at": queued,
			"started_at": queued.Add(time.Minute), "runner_name": map[string]string{"in_progress": "example-1"}[status]}
	}
	answer("/repos/example/app/actions/runs/1/jobs", func(r *http.Request) any { // two pages
		jobs := []any{job(100, "queued", "fleet")}
		if r.FormValue("page") == "1" {
			jobs = nil
			for i := range 100 {
				jobs = append(jobs, job(i, "completed", "fleet"))
			}
		}
		return map[string]any{"jobs": jobs}
	})
	answer("/repos/example/app/actions/runs/2/jobs", func(*http.Request) any {
		return map[string]any{"jobs": []any{job(200, "in_progress", "fleet"), job(201, "completed", "fleet")}}
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	repo, err := github.Open(t.Context(), github.Address{Web: s.URL, API: s.URL}, github.App{ID: 1, Key: pretend.AppKey()}, "example/app", s.Client(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	live, err := repo.Live(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := github.Live{ID: 100, Job: github.Job{Name: "job-100", Run: 1}, Labels: []string{"other", "fleet"}, Queued: queued}
	if len(live) != 2 || !reflect.DeepEqual(live[0], want) || live[1].ID != 200 || live[1].Runner != "example-1" || !live[1].Started.Equal(queued.Add(time.Minute)) {
		t.Errorf("got %+v", live)
	}
}
