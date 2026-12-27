package controller

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	waitTick = 5 * time.Second
	// waitTries is how often GitHub is asked when a job was queued. The pauses between are 10, 30 and 90 seconds.
	waitTries = 4
)

// wait is how long a job waited for its runner.
type wait struct {
	at     time.Time // when it got the runner
	waited time.Duration

	workflow string // of the job; empty if GitHub was not asked
}

// begun is a job that got a runner, until GitHub says when it was queued.
type begun struct {
	q       *queue
	run     int64
	at      time.Time
	atLeast time.Duration
	news    bool // its start was in a message, so it belongs into the totals of this controller
	due     time.Time
	tries   int
}

// started notes how long a job waited, or that GitHub has to be asked. The lock must be held.
func (c *Controller) started(q *queue, s github.Started) {
	if b := c.begun[s.Runner]; b != nil {
		b.news = true // the message about its end came first
		return
	}
	if _, known := c.waits[s.Runner]; known {
		return
	}
	b := &begun{q: q, run: s.Job.Run, at: s.At, atLeast: s.AtLeast, news: true, due: time.Now()}
	if b.at.IsZero() {
		b.at = b.due
	}
	if s.Waited > 0 {
		c.settleWait(s.Runner, b, s.Waited, "")
		return
	}
	c.begun[s.Runner] = b
}

// waitedAt returns how long a job waited that ended, as far as it is known. The lock must be held.
func (c *Controller) waitedAt(q *queue, f github.Finished) time.Duration {
	if w, known := c.waits[f.Runner]; known {
		return w.waited
	}
	if f.Waited > 0 {
		return f.Waited
	}
	if c.begun[f.Runner] == nil && !f.Began.IsZero() { // it began before this controller
		c.begun[f.Runner] = &begun{q: q, run: f.Job.Run, at: f.Began, atLeast: f.AtLeast, due: time.Now()}
	}
	return f.AtLeast
}

// know adds a job to the history once. The lock must be held.
func (c *Controller) know(runner string, at time.Time, waited time.Duration, workflow string) {
	if _, known := c.waits[runner]; known {
		return
	}
	now := time.Now()
	maps.DeleteFunc(c.waits, func(_ string, w wait) bool { return now.Sub(w.at) >= 2*status.Remembered })
	c.waits[runner] = wait{at, waited, workflow}
	c.history.Start(now, status.Start{At: at, Waited: waited})
}

func (c *Controller) settleWait(runner string, b *begun, waited time.Duration, workflow string) {
	delete(c.begun, runner)
	c.know(runner, b.at, waited, workflow)
	c.jobs.Learn(runner, waited, workflow)
	if waited > 0 {
		if b.news {
			b.q.totals.Waits.Add(waited)
		}
	}
}

// askWaits asks GitHub when the jobs were queued that got a runner. It is for the status only, so nobody waits for it.
func (c *Controller) askWaits(ctx context.Context) {
	due := map[runID][]string{}
	sources := map[*repository]Source{}
	c.mu.Lock()
	for runner, b := range c.begun {
		if !b.due.After(time.Now()) {
			id := runID{b.q.repo, b.run}
			due[id] = append(due[id], runner)
			sources[id.repo] = id.repo.source
		}
	}
	c.mu.Unlock()
	for id, runners := range due {
		call, cancel := context.WithTimeout(ctx, callTime)
		queued, err := sources[id.repo].Queued(call, id.id)
		cancel()
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		for _, runner := range slices.Sorted(slices.Values(runners)) {
			b := c.begun[runner]
			if j, ok := queued[runner]; ok {
				if url := c.runURL(id.repo.Name, id.id); c.triggers.Of(url).Event != "" { // a branch alone does not say what it is
					c.triggers.Learn(url, status.Trigger{Branch: j.Branch}, time.Now())
				}
				c.settleWait(runner, b, max(b.atLeast, b.at.Sub(j.At)), j.Workflow)
				continue
			}
			b.due = time.Now().Add(failPause * time.Duration([]int{1, 3, 9, 0}[b.tries]))
			if b.tries++; b.tries == waitTries {
				c.log.Warn("GitHub does not say when a job was queued, so it may have waited longer", "repository", id.repo.Name, "runner", runner,
					"waited", b.atLeast.String(), "error", err)
				c.settleWait(runner, b, b.atLeast, "")
			}
		}
		c.mu.Unlock()
	}
}
