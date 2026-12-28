package controller

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

// suffix is what follows the name of the fleet in the name of a runner: the rest of the VM's name, and four characters more.
var suffix = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}$`)

// ours tells whether this fleet gives such names to its runners.
func (c *Controller) ours(runner string) bool {
	rest, ok := strings.CutPrefix(runner, c.settings.Fleet+"-")
	return ok && suffix.MatchString(rest)
}

// lookBack asks GitHub which jobs of this fleet ended before the start, also while no controller ran. It is for the status only, so nobody
// waits for it.
func (c *Controller) lookBack(ctx context.Context) {
	for pause(ctx, repeatTick) {
		var next *repository
		left := false
		c.mu.Lock()
		for _, r := range c.repos {
			left = left || !r.asked
			if !r.asked && r.source != nil && !r.public && next == nil {
				next = r
			}
		}
		c.mu.Unlock()
		if !left {
			return
		}
		if next != nil {
			c.lookBackIn(ctx, next)
		}
	}
}

func (c *Controller) lookBackIn(ctx context.Context, repo *repository) {
	since := time.Now().Add(-status.Remembered)
	var ended []github.EndedJob
	var from time.Time
	var err error
	for wait := failPause; ; wait *= 3 {
		call, cancel := context.WithTimeout(ctx, callTime)
		ended, from, err = repo.source.Ended(call, since, c.ours)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil || wait > 10*time.Minute {
			break
		}
		pause(ctx, wait)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	repo.asked = true
	if err != nil {
		repo.problem = "GitHub did not say which jobs of " + repo.Name + " ended before"
		c.log.Warn("the jobs that ended before the start are not known", "repository", repo.Name, "error", err)
		return
	}
	repo.from = from
	if from.After(since) {
		repo.problem = repo.Name + " had too many workflow runs to ask for all"
	}
	var jobs []status.Job
	for _, j := range ended {
		i := slices.IndexFunc(c.queues, func(q *queue) bool { return q.repo == repo && slices.Contains(j.Labels, q.profile) })
		if i < 0 {
			continue
		}
		jobs = append(jobs, status.Job{
			Name: j.Name, Workflow: j.Workflow, Repository: repo.Name, Profile: c.queues[i].profile, Runner: j.Runner, URL: c.runURL(repo.Name, j.Run), Result: github.Result(j.Conclusion),
			Ended: j.Completed, Waited: j.Waited(), Ran: j.Ran(), Repeated: j.Repeated, Cloud: c.home(vmOf(j.Runner)),
		})
	}
	c.jobs.Fill(jobs)
	for _, j := range ended {
		c.triggers.Learn(c.runURL(repo.Name, j.Run), j.Trigger, time.Now())
	}
	for _, j := range jobs {
		c.jobs.Learn(j.Runner, j.Waited, j.Workflow)
	}
	for _, j := range ended {
		if !j.Started.IsZero() && c.begun[j.Runner] == nil {
			c.know(j.Runner, j.Started, j.Waited(), j.Workflow)
		}
	}
	c.log.Info("jobs that ended before the start", "repository", repo.Name, "jobs", len(jobs))
}

// used is what a job used, and when its VM last said so.
type used struct {
	at time.Time
	status.Usage
}

// addEnded adds the jobs that ended to a status. The lock must be held.
func (c *Controller) addEnded(f *status.Fleet) {
	f.Ended = c.jobs.Last(f.Now)
	for i := range f.Ended {
		j := &f.Ended[i]
		j.Trigger = c.triggers.Of(j.URL)
		if j.Cloud == "" {
			j.Cloud = c.home(vmOf(j.Runner)) // the clouds may have answered later than GitHub
		}
		if u, known := c.used[j.Runner]; known {
			j.Usage = u.Usage
		}
		_, lost := c.lostRunners[j.Runner]
		lost = lost || j.Lost // the history knows it
		// An earlier controller may have noticed it.
		if gone, ok := c.lostVMs[vmOf(j.Runner)]; ok && j.Result == "failed" && !j.Ended.Before(gone.Add(-notice)) {
			lost = true
		}
		_, repeated := c.repeated[j.Runner]
		_, givenUp := c.givenUp[j.Runner]
		j.Lost, j.Repeated, j.GivenUp = lost, lost && (repeated || j.Repeated), givenUp || j.GivenUp
	}
	for _, r := range c.repos {
		from, problem := r.from, r.problem
		if !r.asked && !r.public {
			f.EndedAsked = true
			problem = "GitHub is being asked for the earlier ones"
		}
		if from.IsZero() {
			from = c.since
		}
		if !r.public && from.After(f.EndedFrom) {
			f.EndedFrom, f.EndedProblem = from, problem
		}
	}
}

// countEnded counts them for each queue.
func countEnded(f *status.Fleet) {
	for i := range f.Queues {
		q := &f.Queues[i]
		q.Day = status.CountJobs(slices.DeleteFunc(slices.Clone(f.Ended), func(j status.Job) bool {
			return j.Repository != q.Repository || j.Profile != q.Profile
		}))
	}
}
