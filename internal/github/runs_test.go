package github_test

import (
	"errors"
	"fmt"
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
