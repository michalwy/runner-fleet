// Package controller keeps the fleet as large as GitHub's waiting jobs need it. It listens to GitHub, watches the cloud, asks the
// policy what to do, and does it. It has no database: after a restart it reads everything back from the cloud and from GitHub.
package controller

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	decideEvery  = 15 * time.Second
	listEvery    = 30 * time.Second
	listSoon     = 10 * time.Second // while a VM is being deleted
	privateEvery = time.Hour
	// JobTime is how long a job may run by GitHub's default. The cloud deletes a VM that is older than its maximum age by this.
	JobTime = 6 * time.Hour
	// lostFor is how long a lost job is subtracted from GitHub's number, if GitHub does not say before that it ended.
	lostFor = 15 * time.Minute
	// callTime limits every call to the cloud, the creation of a VM included.
	callTime = 5 * time.Minute
	// giveUp is how long the start waits for a scale set that does not work. Then the fleet starts without it.
	giveUp = 4 * time.Minute
	// takenFor is how long somebody else may have one of the scale sets before this controller believes that it is not the only one. It
	// is shorter than giveUp, so that another controller cannot start before this one has ended.
	takenFor = 2 * time.Minute
)

// Settings are the part of the configuration that the controller needs.
type Settings struct {
	Fleet        string
	GitHubURL    string // for links
	Policy       policy.Settings
	Profiles     map[string]Profile
	MaxRetries   map[string]int // by profile: how often a job is repeated that was lost with its VM
	Repositories []Repository
	// Choices returns the chosen variants, by profile, and whether they are known. Nil means that nothing can be chosen.
	Choices func() (chosen map[string]policy.Choice, known bool)
	// Changes returns the settings of the policy that a person changed. Nil means that nothing can be changed.
	Changes func() map[string]string
}

// Profile has the variants by name. One without variants has a single one without a name.
type Profile map[string]Variant

// Variant is what the policy does not need to know about a kind of VM.
type Variant struct {
	Limits     cloud.JobLimits
	Candidates []Candidate // in order
}

// Candidate is one way to create a VM.
type Candidate struct {
	cloud.Machine
	Tier int // one of the same tier is drawn at random for each VM
	// How many jobs share a VM and what each may use, if that is not as in the variant: 0 and nil mean that it is.
	Slots  int
	Limits *cloud.JobLimits
	// What the choice by price needs. All of it is in USD for each hour, and 0 means that it is not known.
	JobTime float64 // as policy.Candidate has it
	Price   float64 // of the machine, if its cloud does not say it
	Extra   float64 // what its VM costs besides
}

func (v Variant) limits(of Candidate) cloud.JobLimits {
	if of.Limits != nil {
		return *of.Limits
	}
	return v.Limits
}

// Repository is one that the fleet serves.
type Repository struct {
	Name     string
	Profiles []string
	Priority int
	Open     func(context.Context) (Source, error)
}

// Source is a repository at GitHub.
type Source interface {
	IsPrivate(ctx context.Context) (bool, error)
	// ScaleSet finds or creates one.
	ScaleSet(ctx context.Context, name string) (ScaleSet, error)

	// These repeat lost jobs.
	Runs(ctx context.Context, since time.Time) ([]github.Run, error)
	Run(ctx context.Context, id int64) (github.Run, error)
	Jobs(ctx context.Context, run int64, attempt int) ([]github.RunJob, error)
	RepeatJob(ctx context.Context, id int64) error
	RepeatFailed(ctx context.Context, run int64) error

	// Live returns the jobs that wait or run, with one call for each workflow run that goes on.
	Live(ctx context.Context) ([]github.Live, error)

	// Queued says when the jobs of a run were queued that have got a runner, by the name of the runner.
	Queued(ctx context.Context, run int64) (map[string]github.QueuedJob, error)
	// Ended returns the jobs that ended since then and whose runner is wanted, and since when they are complete.
	Ended(ctx context.Context, since time.Time, wanted func(runner string) bool) ([]github.EndedJob, time.Time, error)
}

// ScaleSet is the part of github.ScaleSet that the controller needs.
type ScaleSet interface {
	Listen(ctx context.Context, handle func(github.Update)) error
	SetCapacity(n int)
	NewRunner(ctx context.Context, name string) (id int64, config string, err error)
	RemoveRunner(ctx context.Context, id int64) error
	Answered() time.Time
	// Created may be zero, if GitHub did not say it.
	Created() time.Time
}

type source struct{ *github.Repository }

func (s source) ScaleSet(ctx context.Context, name string) (ScaleSet, error) {
	set, err := s.Repository.ScaleSet(ctx, name)
	if err != nil {
		return nil, err
	}
	return set, nil
}

// GitHub makes the real thing a Source.
func GitHub(r *github.Repository) Source { return source{r} }

// Controller runs one fleet.
type Controller struct {
	settings   Settings
	clouds     map[string]cloud.Provider // by name, as in cloud.Machine
	log        *slog.Logger
	repos      []*repository
	queues     []*queue
	candidates []policy.CandidateID

	news    chan struct{} // something changed, decide
	workers sync.WaitGroup

	mu          sync.Mutex
	active      chan struct{}     // closed when no other controller works on this fleet
	waitsFor    string            // the scale set that somebody else has while this controller waits, for people
	reach       map[string]*reach // by cloud
	homes       map[string]string // the cloud of every VM that this controller has heard of, by its name
	vms         map[string]*vm    // by name
	spans       []*policy.Span
	blocks      map[policy.CandidateID]*block
	prices      map[cloud.Kind]price                // of Spot VMs
	past        map[cloud.Kind][]status.PriceChange // the prices of the last 30 days, the oldest first; a slice here never changes
	priceless   map[string]*priceless               // why the prices of a cloud are not known or old, by cloud
	paid        map[string]paid                     // what each VM costs, by its name
	spent       map[string]float64                  // USD since the start, by cloud
	accounted   time.Time                           // up to when that is counted
	history     status.History
	shares      []status.Share // the VMs of each variant, as somebody else remembers them
	jobs        status.Jobs
	used        map[string]used // by jobs, by the name of their runner
	triggers    status.Triggers
	waits       map[string]wait      // of jobs that got a runner, by its name
	begun       map[string]*begun    // runners whose job waited nobody knows how long yet
	since       time.Time            // the first session with GitHub
	made        time.Time            // when New was called
	recalled    bool                 // the history has said which jobs ended before
	begunAt     time.Time            // the start of this controller
	repeated    map[string]time.Time // runners whose lost job was started again
	lostVMs     map[string]time.Time // that the cloud took, and when
	lostRunners map[string]time.Time // that had a job then
	taken       map[string]time.Time // like lostVMs, but only those that the cloud took back
	refused     []status.Refused     // in the last 24 hours
	givenUp     map[string]time.Time // runners whose lost job is not repeated any more
	lostRuns    map[runID]*lostRun
}

type repository struct {
	Repository
	opening chan struct{} // has room for the one who asks GitHub
	source  Source        // nil until GitHub has answered
	public  bool          // then nothing new starts
	asked   bool          // the jobs that ended before the start are known
	from    time.Time     // since when all jobs that ended are known; zero: since the start
	problem string        // why not longer
	current current       // the jobs that wait or run
}

// queue is one scale set: the jobs of a repository for a profile.
type queue struct {
	repo    *repository
	profile string
	set     ScaleSet // nil until GitHub has answered
	settled bool     // it listens, or the start does not wait for it
	heard   bool     // there is a session with GitHub
	wanted  int
	came    []time.Time // when these were first heard of, the oldest first; zero if there was no session then
	running int         // jobs of these that have a runner, as GitHub says
	room    int         // the capacity that GitHub was told
	served  time.Time
	backlog policy.Backlog
	held    int // jobs that wait for a slot instead of a new VM
	soft    int // jobs that wait because of the soft limit
	// ordinary is until when a new VM should not be a Spot VM, because a job was lost too often.
	ordinary time.Time
	totals   status.Totals
	lost     map[string]time.Time // runners that vanished with their job, and when
}

// block keeps a candidate that did not work alone for a while.
type block struct {
	until    time.Time
	failures int
	reason   string
}

// New returns a controller that does nothing yet.
func New(s Settings, clouds map[string]cloud.Provider, log *slog.Logger) *Controller {
	n := &Controller{
		settings: s, clouds: clouds, log: log, reach: map[string]*reach{}, homes: map[string]string{}, news: make(chan struct{}, 1), active: make(chan struct{}),
		vms: map[string]*vm{}, blocks: map[policy.CandidateID]*block{},
		prices: map[cloud.Kind]price{}, past: map[cloud.Kind][]status.PriceChange{}, priceless: map[string]*priceless{},
		lostVMs: map[string]time.Time{}, lostRunners: map[string]time.Time{}, taken: map[string]time.Time{}, repeated: map[string]time.Time{}, lostRuns: map[runID]*lostRun{},
		givenUp: map[string]time.Time{}, waits: map[string]wait{}, begun: map[string]*begun{},
		used: map[string]used{}, paid: map[string]paid{}, spent: map[string]float64{}, made: time.Now(),
	}
	for name := range clouds {
		n.reach[name] = &reach{unsure: make(chan struct{}, 1), back: make(chan struct{}, 1)}
	}
	for _, r := range s.Repositories {
		repo := &repository{Repository: r, opening: make(chan struct{}, 1)}
		n.repos = append(n.repos, repo)
		for _, p := range r.Profiles {
			n.queues = append(n.queues, &queue{repo: repo, profile: p, served: time.Now(), lost: map[string]time.Time{}})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.Profiles)) {
		for _, variant := range slices.Sorted(maps.Keys(s.Profiles[name])) {
			for i := range s.Profiles[name][variant].Candidates {
				n.candidates = append(n.candidates, policy.CandidateID{Profile: name, Variant: variant, Index: i})
			}
		}
	}
	return n
}

// ErrPublic means that anyone could run code on the VMs through a pull request.
var ErrPublic = errors.New("public repository; runner-fleet serves private ones only")

// errWait means that another controller works on this fleet.
var errWait = errors.New("waiting for the other controller")

// Run works until the context ends. The VMs and their jobs go on then, and the next controller takes over.
//
// The sessions with GitHub are the lock between two controllers. This one starts only when nobody else has any of its scale sets, and
// until then it does not even look at the VMs, because another controller may be changing them. Without any session it changes nothing.
// If somebody else has a scale set later, what this one knows is old, so Run ends with github.ErrTaken and should be started again.
func (c *Controller) Run(ctx context.Context) error {
	for {
		err := c.work(ctx)
		if !errors.Is(err, errWait) {
			return err
		}
		c.log.Info("waiting", "reason", err.Error())
		// Two controllers that start together must not meet again and again.
		if !pause(ctx, 5*time.Second+rand.N(20*time.Second)) {
			return nil
		}
	}
}

func (c *Controller) work(ctx context.Context) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer c.workers.Wait()
	defer stop(nil)
	c.mu.Lock()
	c.active = make(chan struct{})
	c.begunAt = time.Now()
	for _, r := range c.reach {
		r.past = past{since: c.begunAt}
	}
	for _, q := range c.queues {
		q.settled = false
	}
	c.mu.Unlock()
	// Prices only need to be read, so the first ones are there before anything is decided.
	for name := range c.clouds {
		c.workers.Go(func() { c.watchPrices(ctx, name) })
	}
	// The first scale set decides between two controllers that start together, so the others come after it.
	first := make(chan struct{})
	for i, q := range c.queues {
		c.workers.Go(func() {
			settled := sync.OnceFunc(func() {
				if i == 0 {
					close(first)
				}
				c.settle(q, stop)
			})
			if i > 0 {
				select {
				case <-ctx.Done():
					return
				case <-first:
				}
			}
			if err := c.attend(ctx, q, settled); err != nil {
				stop(err)
			}
		})
	}
	select {
	case <-ctx.Done():
		return ending(ctx)
	case <-c.active:
	}
	for name := range c.clouds {
		c.mu.Lock()
		c.reach[name].asked = time.Now()
		c.mu.Unlock()
		c.workers.Go(func() { c.recover(ctx, name) })
		// Once the cloud has answered, the VMs that exist can be told from those before.
		count := sync.OnceFunc(func() { c.workers.Go(func() { c.countPast(ctx, name) }) })
		c.workers.Go(func() {
			var last, said time.Time
			every(ctx, listSoon, func() {
				now := time.Now()
				if now.Sub(last) < listEvery-listSoon/2 && !c.deletes(name, now) && !c.awaited(name) {
					return
				}
				last = now
				if err := c.list(ctx, name); err != nil {
					if ctx.Err() == nil && now.Sub(said) >= listEvery-listSoon/2 {
						said = now
						c.log.Error("the cloud does not say which VMs exist", "cloud", name, "error", err)
					}
					c.mu.Lock()
					defer c.mu.Unlock()
					c.reach[name].failed = err.Error()
					c.tell()
					return
				}
				count()
			})
		})
	}
	c.workers.Go(func() {
		every(ctx, privateEvery, func() {
			for _, r := range c.repos {
				c.checkPrivate(ctx, r)
			}
		})
	})
	c.workers.Go(func() { c.lookBack(ctx) })
	c.workers.Go(func() {
		every(ctx, waitTick, func() { c.askWaits(ctx) })
	})
	c.workers.Go(func() { c.watchJobs(ctx) })
	c.workers.Go(func() {
		every(ctx, repeatTick, func() { c.repeatLost(ctx) })
	})
	tick := time.NewTicker(decideEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ending(ctx)
		case <-c.news:
		case <-tick.C:
		}
		c.decide(ctx)
	}
}

// settle notes that the start need not wait for a scale set any more. With the last one the work begins, if there is any session.
func (c *Controller) settle(q *queue, stop context.CancelCauseFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	q.settled = true
	if slices.ContainsFunc(c.queues, func(q *queue) bool { return !q.settled }) {
		return
	}
	if !slices.ContainsFunc(c.repos, func(r *repository) bool { return !r.public }) {
		stop(ErrPublic)
	}
	c.begin()
}

// begin starts the work when all scale sets are settled and there is a session. The lock must be held.
func (c *Controller) begin() {
	if c.working() || !c.leads() || slices.ContainsFunc(c.queues, func(q *queue) bool { return !q.settled }) {
		return
	}
	c.waitsFor = ""
	close(c.active)
}

// working tells whether the work has begun.
func (c *Controller) working() bool {
	select {
	case <-c.active:
		return true
	default:
		return false
	}
}

// leads tells whether there is a session with GitHub, so that no other controller works on this fleet. The lock must be held.
func (c *Controller) leads() bool {
	return slices.ContainsFunc(c.queues, func(q *queue) bool { return q.heard })
}

// ending is nil when somebody wanted the end.
func ending(ctx context.Context) error {
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// every does something now and then again and again.
func every(ctx context.Context, d time.Duration, f func()) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Tell lets the controller decide soon, because a choice has changed.
func (c *Controller) Tell() { c.tell() }

func (c *Controller) tell() {
	select {
	case c.news <- struct{}{}:
	default:
	}
}

func (c *Controller) checkPrivate(ctx context.Context, r *repository) {
	c.mu.Lock()
	at := r.source
	c.mu.Unlock()
	if at == nil {
		return
	}
	private, err := at.IsPrivate(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("GitHub does not say whether the repository is private", "error", err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.public == private {
		c.setPublic(r, !private)
		c.tell()
	}
}

func (c *Controller) setPublic(r *repository, public bool) {
	if r.public == public {
		return
	}
	r.public = public
	if public {
		c.log.Error("paused", "repository", r.Name, "reason", ErrPublic.Error())
	} else {
		c.log.Info("the repository is private again", "repository", r.Name)
	}
}

// open finds a repository at GitHub and whether it is public. All its scale sets need that once.
func (c *Controller) open(ctx context.Context, r *repository) (Source, error) {
	select {
	case r.opening <- struct{}{}:
		defer func() { <-r.opening }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	known := r.source
	c.mu.Unlock()
	if known != nil {
		return known, nil
	}
	at, err := r.Open(ctx)
	if err != nil {
		return nil, err
	}
	private, err := at.IsPrivate(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r.source = at
	c.setPublic(r, !private)
	return at, nil
}

// attend keeps the session of one scale set open. It returns an error if another controller works on this fleet.
func (c *Controller) attend(ctx context.Context, q *queue, settled func()) error {
	log := c.log.With("repository", q.repo.Name, "profile", q.profile)
	began := time.Now()
	var taken time.Time // since when somebody else has it
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		err := c.listen(ctx, q, func(u github.Update) {
			wait, taken = time.Second, time.Time{}
			c.hear(q, u)
			settled()
		})
		c.mu.Lock()
		q.heard = false
		working, leads := c.working(), c.leads()
		c.mu.Unlock()
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case errors.Is(err, github.ErrTaken):
			if taken.IsZero() {
				taken = time.Now()
			}
			// With another session this controller still leads. Then it may be its own session that GitHub has not closed yet.
			if !working {
				c.mu.Lock()
				c.waitsFor = fmt.Sprintf("%s (%s)", q.repo.Name, q.profile)
				c.mu.Unlock()
				return fmt.Errorf("%w: %w", errWait, err)
			}
			if !leads || time.Since(taken) >= takenFor {
				return err
			}
		case errors.Is(err, ErrPublic):
			settled()
			wait = time.Minute // checkPrivate asks GitHub
			if !pause(ctx, wait) {
				return nil
			}
			continue
		case errors.Is(err, github.ErrNotInstalled) || time.Since(began) >= giveUp:
			settled()
		}
		log.Error("not listening to GitHub; no new jobs of this repository start until it works", "error", err)
		if !pause(ctx, wait) {
			return nil
		}
	}
}

// listen finds or creates the scale set and passes on its news. A public repository gets none.
func (c *Controller) listen(ctx context.Context, q *queue, handle func(github.Update)) error {
	c.mu.Lock()
	set := q.set
	c.mu.Unlock()
	if set == nil {
		repo, err := c.open(ctx, q.repo)
		if err != nil {
			return err
		}
		c.mu.Lock()
		public := q.repo.public
		c.mu.Unlock()
		if public {
			return ErrPublic
		}
		if set, err = repo.ScaleSet(ctx, q.profile); err != nil {
			return err
		}
		c.mu.Lock()
		q.set = set
		c.mu.Unlock()
	}
	return set.Listen(ctx, handle)
}

func (c *Controller) hear(q *queue, u github.Update) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.account(time.Now())
	if !q.heard {
		c.log.Info("listening to GitHub", "repository", q.repo.Name, "profile", q.profile, "wanted", u.Wanted)
	}
	now := time.Now()
	q.came = arrived(q.came, u.Wanted, q.heard, now)
	q.heard, q.wanted, q.running = true, u.Wanted, u.Running
	if c.since.IsZero() {
		c.since = now
	}
	q.repo.current.changed = true
	c.begin()
	for _, s := range u.Started {
		c.started(q, s)
		c.triggers.Learn(c.runURL(q.repo.Name, s.Job.Run), s.Trigger, now)
		if v, r := c.runner(s.Runner); r != nil {
			r.job = s.Job
			c.gotJob(v, r)
		}
	}
	for _, f := range u.Finished {
		delete(q.lost, f.Runner)
		c.triggers.Learn(c.runURL(q.repo.Name, f.Job.Run), f.Trigger, now)
		c.finish(q, f)
		c.log.Info("job finished", "repository", q.repo.Name, "runner", f.Runner, "job", f.Job.Name, "result", f.Result)
		if v, r := c.runner(f.Runner); r != nil {
			v.drop(r)
			v.idleSince = later(v.idleSince, time.Now())
			if _, known := c.used[f.Runner]; !known && v.measures {
				v.owes, v.owesSince = f.Runner, now
			}
		}
		if f.Result == "failed" {
			c.failed(q, f)
		}
		if l := c.lostRuns[runID{q.repo, f.Job.Run}]; l != nil && l.pause == 0 {
			l.due = time.Now().Add(repeatTick) // perhaps it was the last job of the run
		}
	}
	c.tell()
}

// arrived makes a list of arrivals fit the number of jobs. Those that go are taken for the oldest ones.
func arrived(came []time.Time, wanted int, heard bool, now time.Time) []time.Time {
	if !heard {
		now = time.Time{} // they may be there for long
	}
	came = came[max(0, len(came)-wanted):]
	for len(came) < wanted {
		came = append(came, now)
	}
	return came
}

// finish counts a job that ended.
func (c *Controller) finish(q *queue, f github.Finished) {
	q.totals.Finish(f.Result)
	if f.Ran > 0 {
		q.totals.Runs.Add(f.Ran)
	}
	if f.At.IsZero() {
		f.At = time.Now()
	}
	c.jobs.Finish(status.Job{
		Name: f.Job.Name, Repository: q.repo.Name, Profile: q.profile, Runner: f.Runner, URL: c.runURL(q.repo.Name, f.Job.Run), Result: f.Result,
		Ended: f.At, Waited: c.waitedAt(q, f), Ran: f.Ran, Cloud: c.home(vmOf(f.Runner)),
		Workflow: c.waits[f.Runner].workflow,
	})
}

func (c *Controller) runner(name string) (*vm, *runner) {
	for _, v := range c.vms {
		for _, r := range v.runners {
			if r.Name == name {
				return v, r
			}
		}
	}
	return nil, nil
}

func (c *Controller) gotJob(v *vm, r *runner) {
	if !r.busy {
		r.busy, r.stopping, r.since = true, false, time.Now()
		if r.job.Name == "" && r.queue != nil {
			r.queue.repo.current.changed = true
		}
		c.log.Info("job started", "vm", v.Name, "repository", r.Repository, "runner", r.Name)
		delete(c.blocks, v.candidate) // it works
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// rules returns the settings of the policy as they are now, and what is wrong with those that a person changed.
func (c *Controller) rules() (policy.Settings, map[string]error) {
	if c.settings.Changes == nil {
		return c.settings.Policy, nil
	}
	return c.settings.Policy.With(c.settings.Changes())
}

// decide asks the policy and starts what it says. Nothing here waits for the cloud or for GitHub.
func (c *Controller) decide(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.account(now)
	if _, ready := c.ready(now); !ready || !c.leads() || ctx.Err() != nil {
		return
	}
	c.goWithout()
	rules, _ := c.rules()
	state := c.state(now)
	d := policy.Decide(rules, state)
	for _, a := range d.Stop {
		v, r := c.runner(a.Runner)
		r.stopping = true
		v.wake()
		c.log.Info("take runner back", "vm", v.Name, "runner", r.Name, "reason", a.Reason)
	}
	for _, a := range d.Start {
		v, q := c.vms[a.VM], c.queues[a.Queue]
		r := &runner{queue: q, Runner: cloud.Runner{Name: v.Name + "-" + random(2), Repository: q.repo.Name, Started: now.UTC()}}
		v.runners = append(v.runners, r)
		v.wake()
		c.log.Info("start runner", "vm", v.Name, "repository", q.repo.Name, "runner", r.Name, "reason", a.Reason)
	}
	for _, a := range d.Create {
		c.create(ctx, a, now)
	}
	for _, a := range d.Delete {
		v := c.vms[a.VM]
		c.log.Info("delete VM", "vm", v.Name, "reason", a.Reason)
		if a.Failed {
			c.block(v.candidate, a.Reason)
		}
		why := a.Reason
		if v.phase == policy.Broken {
			why = v.why // it says more
		}
		v.before = v.phase
		v.turn(policy.Deleting, why)
		v.wake()
	}
	for i, q := range c.queues {
		if d.Served[i] {
			q.served = now
		}
		q.backlog = d.Backlog[i]
		if d.Held[i] > 0 && q.held == 0 {
			c.log.Info("wait for a slot", "repository", q.repo.Name, "profile", q.profile, "jobs", d.Held[i],
				"reason", "they would not fill a new VM, and the others will have room")
		}
		if d.Soft[i] > 0 && q.soft == 0 {
			variant := rules.Profiles[q.profile].Active(state.Choices[q.profile], now)
			most, longest := rules.SoftOf(q.profile, variant)
			c.log.Info("wait at the soft limit", "repository", q.repo.Name, "profile", q.profile, "variant", variant, "jobs", d.Soft[i],
				"reason", fmt.Sprintf("soft_max_vms is %d, and they have not waited for %s", most, longest))
		}
		q.held, q.soft = d.Held[i], d.Soft[i]
		if q.repo.public {
			d.Capacity[i] = 0
		}
		if q.set != nil {
			q.room = d.Capacity[i]
			q.set.SetCapacity(q.room)
		}
	}
	c.history.See(c.status(now))
}

func (c *Controller) state(now time.Time) policy.State {
	c.spans = slices.DeleteFunc(c.spans, func(s *policy.Span) bool { return !s.Until.IsZero() && now.Sub(s.Until) > 24*time.Hour })
	s := policy.State{Now: now, Seed: rand.Uint64()}
	s.Unknown, _ = c.ready(now)
	if c.settings.Choices != nil {
		chosen, known := c.settings.Choices()
		s.Choices, s.ChoicesUnknown = chosen, !known
	}
	for _, id := range c.candidates {
		own := c.settings.Profiles[id.Profile][id.Variant].Candidates[id.Index]
		way := policy.Candidate{ID: id, Cloud: own.Cloud, Silent: c.reach[own.Cloud].answered.IsZero(), Tier: own.Tier, Slots: own.Slots, Spot: own.Spot, JobTime: own.JobTime}
		way.Price = c.priceOf(own).USD
		if b := c.blocks[id]; b != nil {
			way.Blocked = b.until
		}
		s.Candidates = append(s.Candidates, way)
	}
	var spans []policy.Span
	for _, p := range c.spans {
		spans = append(spans, *p)
	}
	s.VMHours, s.AssumedHours = policy.Hours(spans, now), c.assumed(now)
	alive, busy := map[*queue]int{}, map[*queue]int{}
	for _, name := range slices.Sorted(maps.Keys(c.vms)) {
		v := c.vms[name]
		p := policy.VM{Name: name, Cloud: v.machine.Cloud, Profile: v.profile, Variant: v.variant, Candidate: v.candidate, Slots: v.slots, Phase: v.phase, Created: v.created, IdleSince: v.idleSince, Used: v.used}
		if slow, ok := c.of(v).(cloud.Slow); ok {
			p.StartTime = slow.StartTime()
		}
		for _, r := range v.runners {
			alive[r.queue]++
			if r.busy {
				busy[r.queue]++
			}
			p.Runners = append(p.Runners, policy.Runner{
				Name: r.Name, Queue: slices.Index(c.queues, r.queue), Started: r.Started, Busy: r.busy, Stopping: r.stopping,
			})
		}
		s.VMs = append(s.VMs, p)
	}
	for _, q := range c.queues {
		maps.DeleteFunc(q.lost, func(_ string, since time.Time) bool { return now.Sub(since) > lostFor })
		p := policy.Queue{
			Repository: q.repo.Name, Profile: q.profile, Priority: q.repo.Priority, Wanted: q.wanted, Lost: len(q.lost), Served: q.served, Backlog: q.backlog,
			Ordinary: now.Before(q.ordinary), Queued: c.queuedSince(q),
		}
		switch {
		case q.repo.public:
			p.Wanted = 0
		case !q.heard: // the number is old, so nothing new starts because of it
			p.Wanted = min(p.Wanted, alive[q]+p.Lost)
		}
		if s.Unknown > 0 { // some of the jobs run on VMs that nobody knows, and need no other one
			p.Wanted -= min(p.Wanted, max(0, q.running-busy[q]-p.Lost))
		}
		s.Queues = append(s.Queues, p)
	}
	return s
}

func (c *Controller) create(ctx context.Context, a policy.Create, now time.Time) {
	id := a.Candidate
	variant := c.settings.Profiles[id.Profile][id.Variant]
	own := variant.Candidates[id.Index]
	m := own.Machine
	v := newVM(cloud.Ref{Zone: m.Zone, Name: c.settings.Fleet + "-" + random(4)}, id.Profile, id.Variant, now)
	v.machine = status.Machine{Cloud: m.Cloud, Type: m.Type, Zone: m.Zone, Spot: m.Spot}
	v.candidate, v.limits, v.slots, v.choice = id, variant.limits(own), a.Slots, a.Choice
	v.price = c.priceOf(own).USD
	v.jobTime = own.JobTime
	if v.chosenBy = c.settings.Policy.Profiles[id.Profile].ChooseOf(id.Variant).By; v.chosenBy != "" && v.price <= 0 {
		v.chosenBy = "order"
	}
	c.vms[v.Name], c.homes[v.Name] = v, m.Cloud
	c.spans = append(c.spans, v.span)
	if !m.Spot {
		c.anOrdinaryOne(id)
	}
	c.log.Info("create VM", "vm", v.Name, "profile", v.profile, "variant", v.variant, "cloud", m.Cloud, "type", m.Type, "zone", m.Zone, "spot", m.Spot, "slots", v.slots,
		"reason", a.Reason, "choice", a.Choice)
	c.workers.Go(func() {
		if c.build(ctx, v, m) {
			c.tend(ctx, v)
		}
	})
}

// block leaves a candidate alone: one minute after the first failure, then longer. The lock must be held.
func (c *Controller) block(id policy.CandidateID, reason string) {
	if id == (policy.CandidateID{}) {
		return // from before a restart
	}
	b := c.blocks[id]
	if b == nil {
		b = &block{}
		c.blocks[id] = b
	}
	if time.Now().Before(b.until) {
		return // several failed at once
	}
	pause := min(time.Minute<<min(b.failures, 4), 15*time.Minute)
	b.failures++
	b.until, b.reason = time.Now().Add(pause), reason
	m := c.settings.Profiles[id.Profile][id.Variant].Candidates[id.Index]
	c.log.Warn("this kind of VM is left alone", "profile", id.Profile, "variant", id.Variant, "type", m.Type, "zone", m.Zone, "spot", m.Spot,
		"for", pause.String(), "reason", reason)
}

// random returns 2n characters.
func random(n int) string {
	b := make([]byte, n)
	_, _ = crand.Read(b) // it never fails
	return hex.EncodeToString(b)
}

// deletes says whether a VM was ordered to be deleted a short time ago, so that it is worth asking more often whether it is gone. It
// counts for the limits until then.
func (c *Controller) deletes(in string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.vms {
		if v.machine.Cloud == in && v.phase == policy.Deleting && now.Sub(v.deleted) < deleteAgain {
			return true
		}
	}
	return false
}

// awaited says whether a cloud has not answered since the start, so that it is worth asking more often.
func (c *Controller) awaited(in string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reach[in].answered.IsZero()
}

// list compares the list of one cloud with what the controller knows.
func (c *Controller) list(ctx context.Context, in string) error {
	began := time.Now()
	call, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	vms, err := c.clouds[in].List(call)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, found := range vms {
		seen[found.Name] = true
		c.mu.Lock()
		v := c.vms[found.Name]
		c.mu.Unlock()
		if v == nil {
			if v, err = c.adopt(call, in, found); err != nil {
				return fmt.Errorf("take over %s: %w", found.Ref, err)
			}
			c.mu.Lock()
			c.vms[v.Name], c.homes[v.Name] = v, in
			c.replace(v)
			c.mu.Unlock()
			c.workers.Go(func() { c.tend(ctx, v) })
		}
		c.mu.Lock()
		if !found.Stopped {
			v.seen = began
		}
		// While its creation goes on, build finds out why it has stopped: the cloud lists a VM without capacity like that for a moment.
		if found.Stopped && !v.guarded && !v.exists.IsZero() {
			c.log.Warn("the VM has stopped", "vm", v.Name)
			c.lose(v)
			v.turn(policy.Deleting, "it has stopped")
			v.guarded = true
			v.wake()
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, v := range c.vms {
		// A VM that was created while the cloud made its list may be missing in it.
		if v.machine.Cloud == in && !seen[name] && !v.exists.IsZero() && v.exists.Before(began) {
			c.log.Info("the VM is gone", "vm", name)
			c.lose(v)
			c.forget(v)
		}
	}
	r := c.reach[in]
	if r.answered.IsZero() && r.without {
		r.past.since = time.Now() // nobody watched its VMs until now
		c.log.Info("the cloud has answered for the first time since the start", "cloud", in)
	}
	if p := c.priceless[in]; p != nil && (r.answered.IsZero() || r.failed != "") {
		select {
		case r.back <- struct{}{}: // what kept the cloud from answering may have kept its prices too
		default:
		}
	}
	r.answered, r.failed = time.Now(), ""
	c.tell()
	return nil
}

// lose remembers the jobs that ran on a VM which is gone. GitHub counts them for some minutes more.
func (c *Controller) lose(v *vm) {
	if v.guarded {
		return // the controller deleted it itself, without a job
	}
	c.vmLost(v)
	for _, r := range v.runners {
		if r.busy {
			c.jobLost(r.queue, r.job.Run, r.Name)
			if r.queue != nil {
				r.queue.lost[r.Name] = time.Now()
			}
		}
	}
	v.runners = nil
}

// forget ends the worker of a VM that does not exist any more.
func (c *Controller) forget(v *vm) {
	c.account(time.Now())
	v.gone, v.span.Until = true, time.Now()
	delete(c.vms, v.Name)
	v.wake()
	c.tell()
}
