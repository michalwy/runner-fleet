package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Reader looks at the workflow runs of a repository again and again. It remembers the answers, because GitHub does not count a question whose
// answer is still the same. It is not for several goroutines.
type Reader struct {
	rest  *rest
	name  string // owner/name of the repository
	known map[string]known
	spent int // of the calls, those that GitHub counted
	same  int // and the others
	left  int
	reset time.Time
}

type known struct {
	mark   string
	answer any
	used   time.Time
}

// forgetAfter is how long an answer is kept that nobody asks for.
const forgetAfter = 20 * time.Minute

// Reader returns one that knows nothing yet.
func (r *Repository) Reader() *Reader { return newReader(r.rest, r.name) }

func newReader(r *rest, name string) *Reader {
	return &Reader{rest: r, name: name, known: map[string]known{}}
}

// Spent returns how many calls there were since this was asked last: those that GitHub counts, and those whose answer was still the same.
func (r *Reader) Spent() (counted, same int) {
	counted, same = r.spent, r.same
	r.spent, r.same = 0, 0
	return counted, same
}

// Left returns how many calls GitHub allows until a time. The fleet needs some of them. The time is zero while nothing is known.
func (r *Reader) Left() (calls int, until time.Time) { return r.left, r.reset }

// Limited tells whether GitHub refused a call because there were too many, or because it is not allowed.
func Limited(err error) bool {
	var e *apiError
	return errors.As(err, &e) && (e.Status == http.StatusForbidden || e.Status == http.StatusTooManyRequests)
}

func ask[T any](ctx context.Context, r *Reader, path string) (*T, error) {
	token, err := r.rest.installationToken(ctx)
	if err != nil {
		return nil, err
	}
	before := r.known[path]
	reply := new(T)
	header, same, err := r.rest.exchange(ctx, http.MethodGet, "/repos/"+r.name+path, token, before.mark, nil, reply)
	if n, bad := strconv.Atoi(header.Get("X-RateLimit-Remaining")); bad == nil {
		if at, bad := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); bad == nil {
			r.left, r.reset = n, time.Unix(at, 0)
		}
	}
	if same {
		r.same++
	} else {
		r.spent++
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if same {
		reply = before.answer.(*T)
	} else {
		before = known{mark: header.Get("ETag"), answer: reply}
	}
	before.used = now
	r.known[path] = before
	for path, k := range r.known {
		if now.Sub(k.used) > forgetAfter {
			delete(r.known, path)
		}
	}
	return reply, nil
}

// RunsPage is how many runs Runs returns at most.
const RunsPage = 50

// Runs returns a page of the workflow runs, the newest first. The first page is 1.
func (r *Reader) Runs(ctx context.Context, page int) ([]Run, error) {
	reply, err := ask[struct {
		Runs []Run `json:"workflow_runs"`
	}](ctx, r, fmt.Sprintf("/actions/runs?per_page=%d&page=%d", RunsPage, page))
	if err != nil {
		return nil, fmt.Errorf("runs of %s: %w", r.name, err)
	}
	return reply.Runs, nil
}

// Run returns one workflow run, or ErrGone.
func (r *Reader) Run(ctx context.Context, id int64) (Run, error) {
	run, err := ask[Run](ctx, r, fmt.Sprintf("/actions/runs/%d", id))
	if err != nil {
		return Run{}, r.gone(id, err)
	}
	return *run, nil
}

func (r *Reader) gone(run int64, err error) error {
	if isMissing(err) {
		return ErrGone
	}
	return fmt.Errorf("run %d of %s: %w", run, r.name, err)
}

// AnyJob is a job in any state, on any runner.
type AnyJob struct {
	EndedJob
	Status string `json:"status"`
	Group  string `json:"runner_group_name"`
}

// Hosted tells whether GitHub's own runners have it. While it waits, nobody knows.
func (j AnyJob) Hosted() bool { return j.Group == "GitHub Actions" }

// Jobs returns the jobs of all attempts of a run, or ErrGone. A job that was not repeated is in the later attempts too, with the same runner
// and times and another id.
func (r *Reader) Jobs(ctx context.Context, run int64) (all []AnyJob, err error) {
	for page := 1; ; page++ {
		reply, err := ask[struct {
			Jobs []AnyJob `json:"jobs"`
		}](ctx, r, fmt.Sprintf("/actions/runs/%d/jobs?filter=all&per_page=%d&page=%d", run, pageSize, page))
		if err != nil {
			return nil, r.gone(run, err)
		}
		all = append(all, reply.Jobs...)
		if len(reply.Jobs) < pageSize {
			return all, nil
		}
	}
}
