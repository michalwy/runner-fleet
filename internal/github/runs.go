package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// ErrGone means that a workflow run does not exist any more.
var ErrGone = errors.New("no such workflow run")

// The results of runs and jobs that matter here. GitHub's messages about jobs use other words than its REST API.
const (
	Failure   = "failure"
	Cancelled = "cancelled"
)

// Result translates a conclusion into the word that GitHub's messages use.
func Result(conclusion string) string {
	switch conclusion {
	case "success":
		return "succeeded"
	case Failure, "timed_out":
		return "failed"
	case Cancelled:
		return "canceled"
	}
	return conclusion
}

// Run is one workflow run.
type Run struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Attempt    int    `json:"run_attempt"`

	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
	Began   time.Time `json:"run_started_at"` // the current attempt
	Name    string    `json:"name"`           // of the workflow

	Repository struct {
		Private *bool `json:"private"` // nil: GitHub did not say it
	} `json:"repository"`

	Event        string `json:"event"`
	Branch       string `json:"head_branch"`
	Commit       string `json:"head_sha"`
	PullRequests []struct {
		Number int `json:"number"`
		Head   struct {
			Commit string `json:"sha"`
		} `json:"head"`
	} `json:"pull_requests"`
}

// Trigger says what the run is for. GitHub lists the pull requests of the branch that are open now, and not those of the time of the run. So a branch
// that is used again would give an old run a wrong number, and only one with the commit of the run counts. Afterwards the number is not known.
func (r Run) Trigger() status.Trigger {
	t := status.TriggerOf(r.Event, r.Branch)
	for _, p := range r.PullRequests {
		if t.ForPR() && t.PR == 0 && p.Head.Commit != "" && p.Head.Commit == r.Commit {
			t.PR = p.Number
		}
	}
	return t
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

// EndedJob is a job that a runner has had.
type EndedJob struct {
	RunJob
	Workflow string    `json:"workflow_name"`
	Run      int64     `json:"run_id"`
	Attempt  int       `json:"run_attempt"`
	Created  time.Time `json:"created_at"`
	Started  time.Time `json:"started_at"`
	Branch   string    `json:"head_branch"`
	Repeated bool      `json:"-"` // it has run again in a later attempt

	Trigger status.Trigger `json:"-"` // only of Repository.Ended
}

// Waited is the time until it began, or 0 if GitHub does not say it.
func (j EndedJob) Waited() time.Duration { return between(j.Created, j.Started) }

// Ran is the time from then to its end, or 0 if GitHub does not say it.
func (j EndedJob) Ran() time.Duration { return between(j.Started, j.Completed) }

func between(a, b time.Time) time.Duration {
	if a.IsZero() || b.IsZero() {
		return 0
	}
	return max(0, b.Sub(a))
}

// mostRuns limits how many runs Ended looks at, because each needs a call of its own. GitHub allows 5000 calls per hour.
const mostRuns = 300

// atOnce is how many of these calls go on at the same time. GitHub allows 100.
const atOnce = 8

// Ended returns the jobs that ended since then and whose runner is wanted, whatever attempt of a run they were in. If there are too many
// runs, the jobs of the oldest ones are missing, and from is later than since.
func (r *Repository) Ended(ctx context.Context, since time.Time, wanted func(runner string) bool) (ended []EndedJob, from time.Time, err error) {
	runs, err := r.Runs(ctx, since.Add(-time.Hour)) // a run can begin long before its jobs end
	if err != nil {
		return nil, from, err
	}
	from = since
	slices.SortFunc(runs, func(a, b Run) int { return b.Created.Compare(a.Created) })
	if len(runs) > mostRuns {
		runs = runs[:mostRuns]
		if oldest := runs[mostRuns-1].Created; oldest.After(from) {
			from = oldest
		}
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	found := make([][]EndedJob, len(runs))
	places := make(chan struct{}, atOnce)
	var calls sync.WaitGroup
	for i, run := range runs {
		places <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		calls.Go(func() {
			defer func() { <-places }()
			var err error
			if found[i], err = r.endedIn(ctx, run, since, wanted); err != nil {
				stop(err) // the first one counts
			}
		})
	}
	calls.Wait()
	if ctx.Err() != nil {
		return nil, from, context.Cause(ctx)
	}
	return slices.Concat(found...), from, nil
}

// everyAttempt returns the jobs of all attempts of a run. A job that was not repeated is in the later attempts too, with the same runner.
func (r *Repository) everyAttempt(ctx context.Context, run int64) (all []EndedJob, err error) {
	for page := 1; ; page++ {
		var reply struct {
			Jobs []EndedJob `json:"jobs"`
		}
		path := fmt.Sprintf("/actions/runs/%d/jobs?filter=all&per_page=%d&page=%d", run, pageSize, page)
		if err := r.rest.call(ctx, http.MethodGet, path, &reply); err != nil {
			return nil, fmt.Errorf("jobs of run %d of %s: %w", run, r.name, err)
		}
		all = append(all, reply.Jobs...)
		if len(reply.Jobs) < pageSize {
			return all, nil
		}
	}
}

// QueuedJob is what GitHub's messages do not say about a job.
type QueuedJob struct {
	At       time.Time
	Workflow string // its name
	Branch   string // of its run
}

// Queued says when the jobs of a run were queued that have got a runner, by the name of the runner.
func (r *Repository) Queued(ctx context.Context, run int64) (map[string]QueuedJob, error) {
	jobs, err := r.everyAttempt(ctx, run)
	if err != nil {
		return nil, err
	}
	queued := map[string]QueuedJob{}
	for _, j := range jobs {
		if known, ok := queued[j.Runner]; j.Runner != "" && !j.Created.IsZero() && (!ok || j.Created.Before(known.At)) {
			queued[j.Runner] = QueuedJob{j.Created, j.Workflow, j.Branch}
		}
	}
	return queued, nil
}

func (r *Repository) endedIn(ctx context.Context, run Run, since time.Time, wanted func(string) bool) ([]EndedJob, error) {
	jobs, err := r.everyAttempt(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	first, last := map[string]EndedJob{}, map[string]int{}
	for _, j := range jobs {
		if j.Completed.Before(since) || !wanted(j.Runner) {
			continue
		}
		last[j.Runner] = max(last[j.Runner], j.Attempt)
		if known, ok := first[j.Runner]; !ok || j.Attempt < known.Attempt {
			first[j.Runner] = j
		}
	}
	var ended []EndedJob
	for name, j := range first {
		j.Repeated, j.Trigger = last[name] < run.Attempt, run.Trigger()
		ended = append(ended, j)
	}
	return ended, nil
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
