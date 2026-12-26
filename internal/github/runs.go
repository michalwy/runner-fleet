package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// ErrGone means that a workflow run does not exist any more.
var ErrGone = errors.New("no such workflow run")

// The results of runs and jobs that matter here. GitHub's messages about jobs use other words than its REST API.
const (
	Failure   = "failure"
	Cancelled = "cancelled"
)

// Run is one workflow run.
type Run struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Attempt    int    `json:"run_attempt"`
}

// Done tells whether the current attempt has ended. Before that GitHub repeats nothing.
func (r Run) Done() bool { return r.Status == "completed" }

// RunJob is one job of an attempt of a run. A repeated run has new ids for all jobs, but those that were not repeated keep their result
// and the name of their runner.
type RunJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
	Runner     string `json:"runner_name"`

	Labels    []string  `json:"labels"`       // of its runs-on
	Completed time.Time `json:"completed_at"` // zero while it runs
}

// Run asks for a workflow run.
func (r *Repository) Run(ctx context.Context, id int64) (Run, error) {
	var run Run
	err := r.rest.call(ctx, http.MethodGet, fmt.Sprintf("/actions/runs/%d", id), &run)
	var e *apiError
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return run, ErrGone
	}
	if err != nil {
		return run, fmt.Errorf("run %d of %s: %w", id, r.name, err)
	}
	return run, nil
}

// Runs returns the workflow runs that began since then, but at most the newest 1000.
func (r *Repository) Runs(ctx context.Context, since time.Time) ([]Run, error) {
	const most = 10 // pages
	var all []Run
	for page := 1; page <= most; page++ {
		var reply struct {
			Runs []Run `json:"workflow_runs"`
		}
		q := url.Values{"created": {">=" + since.UTC().Format(time.RFC3339)}}
		if err := r.rest.call(ctx, http.MethodGet, fmt.Sprintf("/actions/runs?%s&per_page=%d&page=%d", q.Encode(), pageSize, page), &reply); err != nil {
			return nil, fmt.Errorf("runs of %s: %w", r.name, err)
		}
		all = append(all, reply.Runs...)
		if len(reply.Runs) < pageSize {
			break
		}
	}
	return all, nil
}

// Jobs returns all jobs of one attempt of a run.
func (r *Repository) Jobs(ctx context.Context, run int64, attempt int) ([]RunJob, error) {
	var all []RunJob
	for page := 1; ; page++ {
		var reply struct {
			Jobs []RunJob `json:"jobs"`
		}
		path := fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs?per_page=%d&page=%d", run, attempt, pageSize, page)
		if err := r.rest.call(ctx, http.MethodGet, path, &reply); err != nil {
			return nil, fmt.Errorf("jobs of run %d of %s: %w", run, r.name, err)
		}
		all = append(all, reply.Jobs...)
		if len(reply.Jobs) < pageSize {
			return all, nil
		}
	}
}

// RepeatJob runs one job again, and the jobs that depend on it.
func (r *Repository) RepeatJob(ctx context.Context, id int64) error {
	if err := r.rest.call(ctx, http.MethodPost, fmt.Sprintf("/actions/jobs/%d/rerun", id), nil); err != nil {
		return fmt.Errorf("repeat job %d of %s: %w", id, r.name, err)
	}
	return nil
}

// RepeatFailed runs all jobs of a run again that failed, and the jobs that depend on them.
func (r *Repository) RepeatFailed(ctx context.Context, run int64) error {
	if err := r.rest.call(ctx, http.MethodPost, fmt.Sprintf("/actions/runs/%d/rerun-failed-jobs", run), nil); err != nil {
		return fmt.Errorf("repeat the failed jobs of run %d of %s: %w", run, r.name, err)
	}
	return nil
}
