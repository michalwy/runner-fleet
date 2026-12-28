package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	repeatTick = 5 * time.Second
	// runEvery is how often the controller asks whether a run with lost jobs has ended.
	runEvery = time.Minute
	// repeatFor is how long it keeps trying. A run can wait for other jobs for a long time.
	repeatFor = 24 * time.Hour
	// notice is the time between Google's notice and the end of a Spot VM, and a little more. A job that failed so shortly before its VM
	// was gone was lost with it.
	notice = 35 * time.Second
	// reportTime is how long after a failure the report surely says if it was the end of the VM.
	reportTime = 5 * time.Second
	// unsureTime is how long after a failure on an unknown VM the cloud surely says if it took that VM back.
	unsureTime = 2 * time.Minute
	// ordinaryAfter is after how many losses a job deserves a VM that nobody takes back, and ordinaryFor how long that wish lasts.
	ordinaryAfter = 2
	ordinaryFor   = 30 * time.Minute
)

// failure is a job that failed on a VM that seems to work.
type failure struct {
	runner string
	run    int64
	queue  *queue
	at     time.Time
}

type runID struct {
	repo *repository
	id   int64
}

// lostRun is a workflow run with jobs whose VM is gone. They are repeated when the run has ended.
type lostRun struct {
	runners map[string]*queue // that had the jobs
	since   time.Time
	due     time.Time // the next question
	pause   time.Duration
}

// vmOf returns the name of the VM of a runner, which is a part of its own name.
func vmOf(runner string) string { return runner[:max(0, strings.LastIndex(runner, "-"))] }

// jobLost remembers a job that must be repeated. The lock must be held.
func (c *Controller) jobLost(q *queue, run int64, runner string) {
	c.countLost(q, runner)
	if q == nil || run == 0 {
		return // GitHub has not said yet which job it was, but it will when it notices the loss
	}
	id := runID{q.repo, run}
	l := c.lostRuns[id]
	if l == nil {
		l = &lostRun{runners: map[string]*queue{}, since: time.Now(), due: time.Now().Add(repeatTick)}
		c.lostRuns[id] = l
	}
	l.runners[runner] = q
}

// countLost counts and logs each lost job once, although there may be two signs of it.
func (c *Controller) countLost(q *queue, runner string) {
	if _, ok := c.lostRunners[runner]; ok {
		return
	}
	c.lostRunners[runner] = time.Now()
	repo := ""
	if q != nil {
		repo = q.repo.Name
		q.totals.Lost++
	}
	c.log.Error("job lost", "repository", repo, "runner", runner)
}

// failed decides about a job that GitHub calls failed: it was lost if its VM is gone or about to go. If the VM looks healthy, that may
// still change.
func (c *Controller) failed(q *queue, f github.Finished) {
	name := vmOf(f.Runner)
	v := c.vms[name]
	_, gone := c.lostVMs[name]
	switch {
	case gone || v != nil && v.preempted:
		c.jobLost(q, f.Job.Run, f.Runner)
	case v != nil:
		v.failures = append(v.failures, failure{f.Runner, f.Job.Run, q, time.Now()})
	case strings.HasPrefix(name, c.settings.Fleet+"-"):
		// After a restart it may take a while until its VM is taken over, and the VM may be gone before.
		for _, r := range c.reach {
			select {
			case r.unsure <- struct{}{}:
			default:
			}
		}
	}
}

// vmLost is called when the cloud has taken a VM or says that it will. What failed since the VM was last seen working was lost.
func (c *Controller) vmLost(v *vm) {
	c.lostVMs[v.Name] = time.Now()
	if v.preempted || v.machine.Spot { // others can be gone too, for example if somebody deletes them
		c.takenBack(v.Name, time.Now())
	}
	for _, f := range v.failures {
		if !f.at.Before(v.seen.Add(-notice)) {
			c.jobLost(f.queue, f.run, f.runner)
		}
	}
	v.failures = nil
}

// takenBack notes for the statistics that the cloud took a VM. One without capacity may be in a list of the cloud for a moment, and then it is gone.
func (c *Controller) takenBack(vm string, at time.Time) {
	_, known := c.taken[vm]
	if !known && !slices.ContainsFunc(c.refused, func(r status.Refused) bool { return r.VM == vm }) {
		c.taken[vm] = at
	}
}

// doubt returns when to look at the report of a VM before it is deleted, or zero. When the cloud takes a VM back, its jobs fail and it looks
// idle, and the report that says why comes a moment later. Without it a lost job would look like a real failure.
func (v *vm) doubt(now time.Time) time.Time {
	for _, f := range v.failures {
		if look := f.at.Add(reportTime); v.heard.Before(look) && now.Sub(f.at) < answerTime {
			return look
		}
	}
	// What its last job used would be lost with it. One look is enough, whatever comes of it.
	if look := v.owesSince.Add(reportTime); v.owes != "" && v.heard.Before(look) && now.Sub(v.owesSince) < 2*reportTime {
		return look
	}
	return time.Time{}
}

// unclear says whether a job failed on a VM and its cloud does not say at the moment if the VM still exists. If it was taken back meanwhile, the
// job was lost, and nobody would look any more once the controller itself deletes the VM. The lock must be held.
func (c *Controller) unclear(v *vm) bool {
	return c.reach[v.machine.Cloud].failed != "" && slices.ContainsFunc(v.failures, func(f failure) bool { return !f.at.Before(v.seen.Add(-notice)) })
}

// recover finds the jobs that were lost in one cloud while no controller ran, or that an earlier one had not repeated yet. It does so again when a
// job failed on a VM that the controller does not know.
func (c *Controller) recover(ctx context.Context, in string) {
	for c.awaited(in) {
		if !pause(ctx, repeatTick) {
			return
		}
	}
	for {
		c.recoverAll(ctx, in)
		select {
		case <-ctx.Done():
			return
		case <-c.reach[in].unsure:
		}
		if !pause(ctx, unsureTime) {
			return
		}
	}
}

func (c *Controller) recoverAll(ctx context.Context, in string) {
	since := time.Now().Add(-repeatFor)
	var taken map[string]time.Time
	todo := slices.Clone(c.repos)
	for len(todo) > 0 && pause(ctx, repeatTick) {
		// A repository can work much later than the others.
		c.mu.Lock()
		i := slices.IndexFunc(todo, func(r *repository) bool {
			return slices.ContainsFunc(c.queues, func(q *queue) bool { return q.repo == r && q.heard }) && !r.public
		})
		var source Source
		if i >= 0 {
			source = todo[i].source
		}
		c.mu.Unlock()
		if source == nil {
			continue
		}
		if taken == nil {
			c.persist(ctx, "VMs that the cloud took back", func(ctx context.Context) (err error) {
				taken, err = c.clouds[in].Taken(ctx, since)
				return err
			})
			c.livedIn(in, maps.Keys(taken))
			if taken == nil {
				taken = map[string]time.Time{}
			}
			c.mu.Lock()
			for name, at := range taken {
				c.takenBack(name, at)
				if _, ok := c.lostVMs[name]; !ok {
					c.lostVMs[name] = at
				}
			}
			// A VM can have said that it goes before the cloud says that it is gone.
			for name, at := range c.lostVMs {
				if _, ok := taken[name]; !ok && c.home(name) == in {
					taken[name] = at
				}
			}
			c.mu.Unlock()
			if len(taken) == 0 {
				return
			}
		}
		repo := todo[i]
		c.recoverIn(ctx, repo, source, since, taken)
		todo = slices.Delete(todo, i, i+1)
	}
}

// persist tries something some times, because it is only done once. It returns whether it worked.
func (c *Controller) persist(ctx context.Context, what string, do func(context.Context) error) bool {
	for wait := failPause; ctx.Err() == nil; wait *= 2 {
		call, cancel := context.WithTimeout(ctx, callTime)
		err := do(call)
		cancel()
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if last := wait > 10*time.Minute; last || errors.Is(err, cloud.ErrForbidden) {
			c.log.Warn("jobs lost before this start are not repeated", "unknown", what, "error", err)
			return false
		}
		pause(ctx, wait)
	}
	return false
}

// recoverIn looks for the jobs of the taken VMs in one repository.
func (c *Controller) recoverIn(ctx context.Context, repo *repository, at Source, since time.Time, taken map[string]time.Time) {
	var runs []github.Run
	c.persist(ctx, "runs of "+repo.Name, func(ctx context.Context) (err error) {
		runs, err = at.Runs(ctx, since)
		return err
	})
	for _, run := range runs {
		if run.Done() && run.Conclusion != github.Failure {
			continue
		}
		var jobs []github.RunJob
		if !c.persist(ctx, fmt.Sprintf("jobs of run %d of %s", run.ID, repo.Name), func(ctx context.Context) (err error) {
			jobs, err = at.Jobs(ctx, run.ID, run.Attempt)
			return err
		}) {
			return // the next one would hardly work better
		}
		c.mu.Lock()
		for _, j := range jobs {
			gone, ok := taken[vmOf(j.Runner)]
			// What failed long before the VM was taken back is a real failure.
			if !ok || j.Conclusion != "" && (j.Conclusion != github.Failure || j.Completed.Before(gone.Add(-notice))) {
				continue
			}
			i := slices.IndexFunc(c.queues, func(q *queue) bool { return q.repo == repo && slices.Contains(j.Labels, q.profile) })
			if i >= 0 {
				c.jobLost(c.queues[i], run.ID, j.Runner)
			}
		}
		c.mu.Unlock()
	}
}

// repeatLost looks after all runs with lost jobs, one after the other.
func (c *Controller) repeatLost(ctx context.Context) {
	c.mu.Lock()
	now := time.Now()
	for _, old := range []map[string]time.Time{c.lostVMs, c.taken, c.lostRunners, c.givenUp, c.repeated} {
		for name, since := range old {
			if now.Sub(since) > repeatFor {
				delete(old, name)
			}
		}
	}
	maps.DeleteFunc(c.used, func(_ string, u used) bool { return now.Sub(u.at) > status.Remembered })
	var due []runID
	for id, l := range c.lostRuns {
		if now.Sub(l.since) > repeatFor {
			c.log.Error("lost jobs not repeated: the run did not end", "repository", id.repo.Name, "run", id.id)
			delete(c.lostRuns, id)
		} else if !now.Before(l.due) && !id.repo.public && c.leads() {
			due = append(due, id)
		}
	}
	c.mu.Unlock()
	for _, id := range due {
		if ctx.Err() != nil {
			return
		}
		c.repeatRun(ctx, id)
	}
}

// repeatRun takes the next step for one run.
func (c *Controller) repeatRun(ctx context.Context, id runID) {
	c.mu.Lock()
	l := c.lostRuns[id]
	runners := map[string]*queue{}
	for name, q := range l.runners {
		runners[name] = q
	}
	source := id.repo.source
	c.mu.Unlock()

	call, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	left, err := c.repeat(call, source, id, runners)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("lost jobs not repeated yet", "repository", id.repo.Name, "run", id.id, "error", err)
		}
		l.pause = min(max(2*l.pause, runEvery), 15*time.Minute)
		l.due = time.Now().Add(l.pause)
		return
	}
	l.pause = 0
	l.due = time.Now().Add(runEvery)
	// Others may have been lost meanwhile.
	for name := range runners {
		if !slices.Contains(left, name) {
			delete(l.runners, name)
		}
	}
	if len(l.runners) == 0 {
		delete(c.lostRuns, id)
	}
}

// repeat repeats what it can, and returns the runners whose jobs have to wait. GitHub refuses while the run goes on, and takes one job at a
// time. The state of the run says what is still to do, so it does no harm if an answer of GitHub is lost.
func (c *Controller) repeat(ctx context.Context, at Source, id runID, runners map[string]*queue) (left []string, err error) {
	for name := range runners {
		left = append(left, name)
	}
	run, err := at.Run(ctx, id.id)
	switch {
	case errors.Is(err, github.ErrGone):
		return nil, nil
	case err != nil:
		return nil, err
	case !run.Done():
		return left, nil
	}
	log := c.log.With("repository", id.repo.Name, "run", id.id)
	if run.Conclusion == github.Cancelled {
		log.Info("lost jobs are not repeated, because the run was cancelled")
		return nil, nil
	}
	jobs, err := at.Jobs(ctx, id.id, run.Attempt)
	if err != nil {
		return nil, err
	}
	var lost []github.RunJob
	losses := map[int64]int{}
	others, cancelled := 0, 0
	for _, j := range jobs {
		q := runners[j.Runner]
		switch {
		case j.Conclusion == github.Cancelled:
			cancelled++
			continue
		case j.Conclusion != github.Failure:
			continue
		case q == nil:
			others++
			continue
		}
		n, err := c.losses(ctx, at, id.id, run.Attempt, j)
		if err != nil {
			return nil, err
		}
		if most := c.settings.MaxRetries[q.profile]; n > most {
			c.mu.Lock()
			if _, ok := c.givenUp[j.Runner]; !ok {
				c.givenUp[j.Runner] = time.Now()
				q.totals.GivenUp++
				log.Error("job given up", "job", j.Name, "losses", n, "max_retries", most)
			}
			c.mu.Unlock()
			others++
			continue
		}
		lost, losses[j.ID] = append(lost, j), n
	}
	if len(lost) == 0 {
		return nil, nil
	}
	// All at once is possible only if nothing else failed, because a real failure is not repeated. It also takes the jobs that GitHub
	// cancelled because one of their matrix was lost.
	all := others == 0 && len(lost)+cancelled > 1
	if !all {
		lost = lost[:1]
	}
	c.mu.Lock()
	for _, j := range lost {
		if losses[j.ID] >= ordinaryAfter {
			runners[j.Runner].ordinary = time.Now().Add(ordinaryFor) // before the job can come back
		}
	}
	c.mu.Unlock()
	if all {
		err = at.RepeatFailed(ctx, id.id)
	} else {
		err = at.RepeatJob(ctx, lost[0].ID)
	}
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, j := range lost {
		log.Info("lost job repeated", "job", j.Name, "losses", losses[j.ID])
		runners[j.Runner].totals.Repeated++
		c.repeated[j.Runner] = time.Now()
		left = slices.DeleteFunc(left, func(name string) bool { return name == j.Runner })
	}
	return left, nil
}

// losses counts how often a job of a run failed on a VM of this fleet and was repeated, this time included. GitHub knows it, so it survives a
// restart. A job that was not repeated is in the next attempt too, with the same runner.
func (c *Controller) losses(ctx context.Context, at Source, run int64, attempt int, job github.RunJob) (int, error) {
	seen := map[string]bool{job.Runner: true}
	for n := 1; n < attempt; n++ {
		jobs, err := at.Jobs(ctx, run, n)
		if err != nil {
			return 0, fmt.Errorf("attempt %d: %w", n, err)
		}
		for _, j := range jobs {
			if j.Name == job.Name && j.Conclusion == github.Failure && strings.HasPrefix(j.Runner, c.settings.Fleet+"-") {
				seen[j.Runner] = true
			}
		}
	}
	return len(seen), nil
}

// anOrdinaryOne notes that a VM is created which nobody takes back. That was what the unlucky jobs of its profile waited for.
func (c *Controller) anOrdinaryOne(id policy.CandidateID) {
	for _, q := range c.queues {
		if q.profile == id.Profile {
			q.ordinary = time.Time{}
		}
	}
}
