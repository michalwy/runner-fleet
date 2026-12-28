package controller

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	currentTick = 5 * time.Second
	// callPause is how long it takes until the next question about jobs, for each call that the last one needed. So all repositories
	// together need at most 1800 of the 5000 calls that GitHub allows in an hour.
	callPause = 2 * time.Second
	// currentSoon is when to ask again if GitHub's API did not know all jobs yet, and currentEvery if nothing changes meanwhile.
	currentSoon = 15 * time.Second
	// nameSoon is the same if a runner has a job without a name. GitHub's messages name it late, and its API within seconds.
	nameSoon     = 5 * time.Second
	currentEvery = time.Minute
)

// current is what GitHub's REST API says about the jobs of a repository that wait or run. Its messages do not name all of them: those for
// which there is no room are not mentioned at all, and a new controller hears nothing about the jobs that run already.
type current struct {
	jobs    []github.Live
	asked   time.Time // before the answer
	changed bool      // since then
	next    time.Time // when to ask even if nothing changes
	fails   bool
}

// known returns the job of a runner. It is empty as long as GitHub has not said it.
func (r *runner) known() github.Job {
	if r.job.Name != "" {
		return r.job
	}
	return r.live.Job
}

// waiting counts the jobs of a queue that GitHub has assigned and that do not run, and those that run without a name. The lock must be held.
func (c *Controller) waiting(q *queue) (waiting, nameless int) {
	waiting = q.wanted - len(q.lost)
	for _, v := range c.vms {
		for _, r := range v.runners {
			if r.queue == q && r.busy {
				waiting--
				if r.known().Name == "" {
					nameless++
				}
			}
		}
	}
	return max(0, waiting), nameless
}

// full tells whether GitHub may keep jobs back.
func (q *queue) full() bool { return q.heard && !q.repo.public && q.wanted >= q.room }

// watchJobs asks for the names of the jobs that wait or run, one repository after the other. It is for the status, and tells a new controller
// how long the jobs have waited already. Nobody waits for it, and it asks only while there is something that the messages did not say.
func (c *Controller) watchJobs(ctx context.Context) {
	for pause(ctx, currentTick) {
		repo, source := c.curious()
		if repo == nil {
			continue
		}
		asked := time.Now()
		call, cancel := context.WithTimeout(ctx, callTime)
		jobs, err := source.Live(call)
		cancel()
		if ctx.Err() != nil {
			return
		}
		runs := map[int64]bool{}
		for _, j := range jobs {
			runs[j.Run] = true
		}
		c.learn(repo, jobs, asked, err)
		pause(ctx, callPause*time.Duration(2+len(runs)))
	}
}

// curious returns the repository to ask next, or nil. It forgets the jobs of those that need no question.
func (c *Controller) curious() (next *repository, source Source) {
	c.mu.Lock()
	defer c.mu.Unlock()
	need := map[*repository]bool{}
	for _, q := range c.queues {
		waiting, nameless := c.waiting(q)
		need[q.repo] = need[q.repo] || q.heard && !q.repo.public && (waiting+nameless > 0 || q.full())
	}
	for _, r := range c.repos {
		switch {
		case !need[r]:
			r.current = current{}
		case r.source == nil || !r.current.changed && time.Now().Before(r.current.next):
		case next == nil || r.current.asked.Before(next.current.asked):
			next, source = r, r.source
		}
	}
	return next, source
}

func (c *Controller) learn(repo *repository, jobs []github.Live, asked time.Time, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := &repo.current
	if err != nil {
		if !now.fails {
			c.log.Warn("GitHub does not name the jobs that wait", "repository", repo.Name, "error", err)
		}
		now.asked, now.changed, now.next, now.fails = asked, false, time.Now().Add(currentEvery), true
		return
	}
	*now = current{jobs: jobs, asked: asked, next: time.Now().Add(currentEvery)}
	c.tell()
	for _, j := range jobs {
		c.triggers.Learn(c.runURL(repo.Name, j.Run), j.Trigger, asked)
	}
	for _, v := range c.vms {
		for _, r := range v.runners {
			if i := slices.IndexFunc(jobs, func(j github.Live) bool { return j.Runner == r.Name }); i >= 0 {
				r.live = jobs[i]
			}
		}
	}
	for _, q := range c.queues {
		if q.repo != repo {
			continue
		}
		if waiting, nameless := c.waiting(q); nameless > 0 {
			now.next = time.Now().Add(nameSoon)
			break
		} else if len(c.waitingJobs(q)) < waiting {
			now.next = time.Now().Add(currentSoon)
		}
	}
}

// waitingJobs returns the jobs of a queue that waited at the last question and did not start since. The lock must be held.
func (c *Controller) waitingJobs(q *queue) (jobs []github.Live) {
	started := map[github.Job]bool{}
	soon := map[string]bool{"": true} // GitHub knows that they have a job, and their VM has not said it yet
	for _, v := range c.vms {
		for _, r := range v.runners {
			if r.queue == q && r.busy {
				started[r.known()] = true
			}
			soon[r.Name] = !r.busy
		}
	}
	for _, j := range q.repo.current.jobs {
		if soon[j.Runner] && slices.Contains(j.Labels, q.profile) && !started[j.Job] {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

// queuedSince returns since when the jobs of a queue wait, the oldest first. It is empty while the last answer is older than the last message,
// because then it can name jobs that do not wait any more. The lock must be held.
func (c *Controller) queuedSince(q *queue) (all []time.Time) {
	if q.repo.current.changed {
		return nil
	}
	for _, j := range c.waitingJobs(q) {
		all = append(all, j.Queued)
	}
	slices.SortFunc(all, time.Time.Compare)
	return all
}

// addCurrent adds the jobs that wait or run to a status. The lock must be held.
func (c *Controller) addCurrent(f *status.Fleet) {
	ended := map[string]time.Time{}
	for _, j := range f.Ended {
		if key := j.URL + " " + j.Name; ended[key].IsZero() { // the newest one is first
			ended[key] = j.Ended
		}
	}
	var waiting, running []status.Current
	hidden := map[string]bool{} // runners whose job is among those that wait
	for i, q := range c.queues {
		n, first := 0, len(waiting)
		for _, j := range c.waitingJobs(q) {
			url := c.runURL(q.repo.Name, j.Run)
			if ended[url+" "+j.Name].After(q.repo.current.asked) {
				continue
			}
			n++
			waiting = append(waiting, status.Current{Name: j.Name, Workflow: j.Workflow, Repository: q.repo.Name, Profile: q.profile, URL: url, Queued: j.Queued})
		}
		known := len(hidden)
		left, started := c.guess(f, q, waiting[first:], hidden)
		waiting, running = append(waiting[:first], left...), append(running, started...)
		n -= len(hidden) - known
		if q.full() {
			f.Queues[i].Held = max(0, n-f.Queues[i].Waiting)
		}
		waiting = append(waiting, q.unnamed(f.Queues[i].AllWaiting()-n)...)
	}
	for _, v := range c.vms {
		for _, r := range v.runners {
			if r.busy && r.queue != nil && !hidden[r.Name] {
				running = append(running, c.runs(r))
			}
		}
	}
	slices.SortFunc(waiting, func(a, b status.Current) int { return cmp.Or(b.Queued.Compare(a.Queued), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(running, func(a, b status.Current) int {
		return cmp.Or(b.Started.Compare(a.Started), cmp.Compare(a.Runner, b.Runner))
	})
	f.Current = slices.Concat(waiting, running)
	for i := range f.Current {
		f.Current[i].Trigger = c.triggers.Of(f.Current[i].URL)
	}
}

// unnamed stands for so many jobs that wait and that GitHub has only counted yet. Its messages say at once how many there are, and the names
// come with the next question, seconds later. For a public repository nobody asks.
func (q *queue) unnamed(n int) (all []status.Current) {
	if q.repo.public {
		return nil
	}
	for i := range max(0, n) {
		one := status.Current{Repository: q.repo.Name, Profile: q.profile}
		if last := len(q.came) - 1 - i; last >= 0 {
			one.Queued = q.came[last]
		}
		all = append(all, one)
	}
	return all
}

// guess finds the jobs of the runners that have one without a name among those that waited at the last question. Otherwise such a job would be in the
// list twice, and one of the two would vanish with the name. If only one can be meant, it gets its name here and leaves those that wait. If not,
// the oldest ones are marked, because GitHub mostly takes them first, and their runners are hidden. The lock must be held.
func (c *Controller) guess(f *status.Fleet, q *queue, waiting []status.Current, hidden map[string]bool) (left, running []status.Current) {
	var nameless []*runner
	for _, v := range c.vms {
		for _, r := range v.runners {
			if r.queue == q && r.busy && r.known().Name == "" {
				nameless = append(nameless, r)
			}
		}
	}
	slices.SortFunc(nameless, func(a, b *runner) int { return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(waiting, func(a, b status.Current) int { return cmp.Or(a.Queued.Compare(b.Queued), cmp.Compare(a.Name, b.Name)) })
	others, _ := c.waiting(q)
	if len(nameless) == 1 && len(waiting) == 1 && others == 0 && !waiting[0].Queued.After(nameless[0].since) {
		r, job := nameless[0], waiting[0]
		for _, v := range f.VMs {
			for i := range v.Runners {
				if v.Runners[i].Name == r.Name {
					v.Runners[i].Job, v.Runners[i].Workflow, v.Runners[i].URL = job.Name, job.Workflow, job.URL
				}
			}
		}
		started := c.runs(r)
		started.Name, started.Workflow, started.URL, started.Queued = job.Name, job.Workflow, job.URL, job.Queued
		started.Waited = max(started.Waited, started.Started.Sub(job.Queued))
		hidden[r.Name] = true
		return nil, []status.Current{started}
	}
	for i, r := range nameless {
		if i == len(waiting) || waiting[i].Queued.After(r.since) {
			break // it was queued after the last question
		}
		waiting[i].Starting, hidden[r.Name] = true, true
	}
	return waiting, nil
}

// workflowOf returns the name of the workflow of a runner's job, as soon as GitHub was asked for it. Its messages do not say it. The lock must be held.
func (c *Controller) workflowOf(r *runner) string {
	return cmp.Or(r.live.Workflow, c.waits[r.Name].workflow)
}

// runs describes the job of a busy runner.
func (c *Controller) runs(r *runner) status.Current {
	repo := r.queue.repo
	job := status.Current{
		Name: r.known().Name, Workflow: c.workflowOf(r), Repository: repo.Name, Profile: r.queue.profile, Runner: r.Name, URL: c.runURL(repo.Name, r.known().Run), Started: r.since,
		Cloud: c.home(vmOf(r.Name)),
	}
	if !r.live.Started.IsZero() {
		job.Queued, job.Started, job.Waited = r.live.Queued, r.live.Started, max(0, r.live.Started.Sub(r.live.Queued))
	}
	if b := c.begun[r.Name]; b != nil {
		job.Started, job.Waited = b.at, max(job.Waited, b.atLeast)
	}
	if w, ok := c.waits[r.Name]; ok {
		job.Started, job.Waited = w.at, w.waited
	}
	return job
}
