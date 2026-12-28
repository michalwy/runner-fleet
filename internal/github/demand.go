package github

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// Live is a job that waits or runs.
type Live struct {
	ID int64
	Job
	Workflow string   // its name
	Labels   []string // in runs-on
	Queued   time.Time

	Trigger status.Trigger
	Runner  string    // that has it; empty while it waits
	Started time.Time // zero while it waits
}

// pageSize is GitHub's maximum.
const pageSize = 100

// Live asks which jobs wait or run now. It only reads, unlike a scale set. It needs one call for each workflow run that goes on, so it
// is for looking, not for running a fleet.
func (r *Repository) Live(ctx context.Context) ([]Live, error) {
	runs := map[int64]Run{}
	for _, status := range []string{"queued", "in_progress"} {
		for page := 1; ; page++ {
			var reply struct {
				Runs []Run `json:"workflow_runs"`
			}
			path := fmt.Sprintf("/actions/runs?status=%s&per_page=%d&page=%d", status, pageSize, page)
			if err := r.rest.call(ctx, http.MethodGet, path, &reply); err != nil {
				return nil, fmt.Errorf("workflow runs of %s: %w", r.name, err)
			}
			for _, run := range reply.Runs {
				runs[run.ID] = run // one may have begun between the two questions
			}
			if len(reply.Runs) < pageSize {
				break
			}
		}
	}
	var live []Live
	for _, run := range slices.Sorted(maps.Keys(runs)) {
		for page := 1; ; page++ {
			var reply struct {
				Jobs []struct {
					ID       int64     `json:"id"`
					Name     string    `json:"name"`
					Workflow string    `json:"workflow_name"`
					Status   string    `json:"status"`
					Labels   []string  `json:"labels"`
					Created  time.Time `json:"created_at"`
					Started  time.Time `json:"started_at"`
					Runner   string    `json:"runner_name"`
				} `json:"jobs"`
			}
			path := fmt.Sprintf("/actions/runs/%d/jobs?per_page=%d&page=%d", run, pageSize, page)
			if err := r.rest.call(ctx, http.MethodGet, path, &reply); err != nil {
				return nil, fmt.Errorf("jobs of run %d of %s: %w", run, r.name, err)
			}
			for _, j := range reply.Jobs {
				one := Live{ID: j.ID, Job: Job{Name: j.Name, Run: run}, Workflow: j.Workflow, Labels: j.Labels, Queued: j.Created, Trigger: runs[run].Trigger()}
				switch j.Status {
				case "in_progress":
					one.Runner, one.Started = j.Runner, j.Started
				case "queued": // GitHub gives it a time of start all the same
				default:
					continue
				}
				live = append(live, one)
			}
			if len(reply.Jobs) < pageSize {
				break
			}
		}
	}
	return live, nil
}
