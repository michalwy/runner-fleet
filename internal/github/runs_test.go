package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func TestRepeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		r, err := open(t, w, "example/app")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Run(t.Context(), 1); !errors.Is(err, github.ErrGone) {
			t.Errorf("a run that does not exist: %v", err)
		}

		// More jobs than fit on a page.
		var jobs []*pretend.Job
		for i := range 130 {
			jobs = append(jobs, &pretend.Job{Name: fmt.Sprint("job-", i), Label: "fleet", Duration: time.Minute})
		}
		w.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: jobs})
		all, err := r.Jobs(t.Context(), 1, 1)
		if err != nil || len(all) != 130 || all[120].Name != "job-120" || all[120].Conclusion != "" {
			t.Fatalf("%d jobs, %v", len(all), err)
		}
		if run, err := r.Run(t.Context(), 1); err != nil || run.Done() || run.Attempt != 1 {
			t.Errorf("at the start: %+v, %v", run, err)
		}
		if err := r.RepeatJob(t.Context(), all[120].ID); err == nil {
			t.Error("repeated a job of a run that goes on")
		}

		w.GitHub.Cancel(jobs[0])
		run, err := r.Run(t.Context(), 1)
		if err != nil || !run.Done() || run.Conclusion != github.Cancelled {
			t.Errorf("after the end: %+v, %v", run, err)
		}
		if err := r.RepeatJob(t.Context(), all[120].ID); err != nil {
			t.Error(err)
		}
		if run, err := r.Run(t.Context(), 1); err != nil || run.Done() || run.Attempt != 2 {
			t.Errorf("in the second attempt: %+v, %v", run, err)
		}
		w.GitHub.Cancel(jobs[0])
		if err := r.RepeatFailed(t.Context(), 1); err != nil {
			t.Error(err)
		}
		if run, err := r.Run(t.Context(), 1); err != nil || run.Attempt != 3 {
			t.Errorf("in the third attempt: %+v, %v", run, err)
		}
	})
}

// Each run needs a call, so there is a limit, and the answer says since when it is complete.
func TestEndedInTooManyRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		r, err := open(t, w, "example/app")
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		for range 310 {
			w.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{{Name: "test", Label: "elsewhere"}}})
			time.Sleep(time.Minute)
		}
		_, from, err := r.Ended(t.Context(), begin, func(string) bool { return true })
		if want := begin.Add(10 * time.Minute); err != nil || !from.Equal(want) {
			t.Errorf("complete since %s, want %s: %v", from, want, err)
		}
		if _, from, err = r.Ended(t.Context(), begin.Add(4*time.Hour), func(string) bool { return true }); err != nil || !from.Equal(begin.Add(4*time.Hour)) {
			t.Errorf("complete since %s: %v", from, err)
		}
	})
}

// The answers about many runs come at the same time, and a failure of one is a failure of all.
func TestEndedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var now, most atomic.Int64
		var refuse atomic.Bool
		w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
			if !strings.HasSuffix(r.URL.Path, "/jobs") {
				return pretend.None
			}
			most.Store(max(most.Load(), now.Add(1)))
			defer now.Add(-1)
			time.Sleep(time.Second)
			if refuse.Load() && strings.Contains(r.URL.Path, "/runs/33/") {
				return pretend.Refused
			}
			return pretend.None
		})
		r, err := open(t, w, "example/app")
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		for range 40 {
			job := &pretend.Job{Name: "test", Label: "elsewhere"}
			w.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{job}})
			w.GitHub.Cancel(job)
		}
		asked := time.Now()
		ended, _, err := r.Ended(t.Context(), begin, func(string) bool { return true })
		if took := time.Since(asked); err != nil || len(ended) != 40 || took > 10*time.Second || most.Load() != 8 {
			t.Errorf("%d jobs after %s, %d calls at once: %v", len(ended), took, most.Load(), err)
		}
		refuse.Store(true)
		if ended, _, err := r.Ended(t.Context(), begin, func(string) bool { return true }); err == nil || errors.Is(err, context.Canceled) || ended != nil {
			t.Errorf("%d jobs although one call failed: %v", len(ended), err)
		}
	})
}
