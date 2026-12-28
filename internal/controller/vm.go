package controller

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	// readEvery keeps below Google's 10 reads per minute and VM.
	readEvery = 7 * time.Second
	// restEvery is for a VM where nothing is expected.
	restEvery = 30 * time.Second
	// firstRead is when a new VM may have reported.
	firstRead = 40 * time.Second
	// signEvery shows the agent that somebody still knows about it.
	signEvery = 10 * time.Minute
	// startTime is how long the start of a job is expected from a new runner.
	startTime = 3 * time.Minute
	// answerTime is how long an agent may take to follow an order.
	answerTime = 3 * time.Minute
	// deleteAgain is when a deletion that has not worked is ordered once more.
	deleteAgain = 3 * time.Minute
	failPause   = 10 * time.Second
)

// vm is one VM. Only its own worker talks to the cloud and to GitHub about it, one call after the other. So changes that come
// while a call is under way are joined together.
type vm struct {
	cloud.Ref
	machine   status.Machine
	profile   string
	variant   string
	slots     int
	limits    cloud.JobLimits    // of its jobs, since it was created
	price     float64            // USD for each hour when it was created; 0 if it is not known, or since the start of another controller
	jobTime   float64            // as policy.Candidate has it; the same
	choice    string             // why its candidate was taken; the same
	chosenBy  string             // as status.VM has it; the same
	candidate policy.CandidateID // none if it was created before the last start of the controller
	created   time.Time
	exists    time.Time // since when it must be in the cloud's list; zero while it is created
	span      *policy.Span
	phase     policy.Phase
	why       string       // it is broken or deleted
	since     time.Time    // of that
	before    policy.Phase // the phase before Deleting, if GitHub refuses to let a runner go
	guarded   bool         // no runner of it can get a job any more, so it may be deleted
	gone      bool
	preempted bool      // the cloud is taking it back
	seen      time.Time // when the cloud last listed it as running
	failures  []failure // jobs that failed on it
	measures  bool      // its agent says what the jobs use
	owes      string    // the last runner whose job has ended and whose use the agent has not said yet
	owesSince time.Time
	idleSince time.Time
	runners   []*runner
	used      bool // it had a runner that is not among them any more

	changed    bool // the orders have not been sent
	seq        int64
	sent       time.Time // the last orders
	sentSeq    int64
	answered   int64     // the last orders that the agent has followed
	unanswered time.Time // since when it owes an answer

	read    time.Time // the last attempt to read the report
	heard   time.Time // the last one that worked
	deleted time.Time // the last order to delete it
	bell    chan struct{}
}

type runner struct {
	cloud.Runner        // without an ID it is not registered at GitHub yet
	queue        *queue // nil if its repository or profile is not in the configuration any more
	busy         bool
	stopping     bool        // nobody needs it, so it is taken away from GitHub
	job          github.Job  // empty if it began before the controller
	live         github.Live // the same from GitHub's REST API, for the status only
	since        time.Time   // when the controller learned that it is busy
}

func newVM(ref cloud.Ref, profile, variant string, created time.Time) *vm {
	return &vm{
		Ref: ref, profile: profile, variant: variant, created: created, idleSince: created, bell: make(chan struct{}, 1),
		span: &policy.Span{VM: ref.Name, Profile: profile, Variant: variant, From: created},
	}
}

// turn notes that the VM is broken or goes, and why.
func (v *vm) turn(to policy.Phase, why string) {
	v.phase, v.why, v.since = to, why, time.Now()
}

func (v *vm) wake() {
	select {
	case v.bell <- struct{}{}:
	default:
	}
}

// drop takes a runner out of the orders, so that the agent removes its container.
func (v *vm) drop(r *runner) {
	v.runners = slices.DeleteFunc(v.runners, func(o *runner) bool { return o == r })
	v.used, v.changed = true, true
	v.wake()
}

// adopt takes over a VM that an earlier controller created.
func (c *Controller) adopt(ctx context.Context, in string, found cloud.VM) (*vm, error) {
	v := newVM(found.Ref, found.Profile, found.Variant, found.Created)
	v.seen = time.Now()
	v.limits, v.slots = found.Orders.Limits, len(found.Orders.Runners)
	if n, ok := c.settings.Policy.Profiles[v.profile].SlotsOf(v.variant); ok && n > 0 {
		v.slots = n
	}
	if n := found.Orders.Slots; n > 0 { // it was made for them, and so was the memory of its jobs
		v.slots = n
	}
	// A version that did not write Used sent orders without a runner only after one, or as a sign after some idle minutes.
	v.used = found.Orders.Used || found.Orders.Seq > 0 && len(found.Orders.Runners) == 0
	v.machine = status.Machine{Cloud: in, Type: found.Type, Zone: found.Zone, Spot: found.Spot}
	v.exists = time.Now()
	v.seq, v.sentSeq, v.sent = found.Orders.Seq, found.Orders.Seq, time.Now()
	for _, r := range found.Orders.Runners {
		if r.Repository == "" && len(c.repos) > 0 {
			r.Repository = c.repos[0].Name // from the first version, which had only one
		}
		own := &runner{Runner: r}
		if i := slices.IndexFunc(c.queues, func(q *queue) bool { return q.repo.Name == r.Repository && q.profile == v.profile }); i >= 0 {
			own.queue = c.queues[i]
		}
		v.runners = append(v.runners, own)
	}
	if !found.Stopped {
		// Without its report the VM would look as if it had never started.
		v.read = time.Now()
		r, err := c.of(v).Report(ctx, v.Ref)
		if err != nil {
			return nil, err
		}
		if r != nil {
			c.mu.Lock()
			c.take(v, r)
			c.mu.Unlock()
		}
	}
	c.log.Info("VM taken over", "vm", v.Name, "profile", v.profile, "variant", v.variant, "cloud", in, "zone", v.Zone, "stopped", found.Stopped, "runners", len(v.runners))
	return v, nil
}

// build creates the VM. If that fails, it makes sure that nothing is left. It returns whether there is still something to tend.
func (c *Controller) build(ctx context.Context, v *vm, m cloud.Machine) bool {
	call, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	err := c.of(v).Create(call, cloud.Spec{
		Name: v.Name, Profile: v.profile, Variant: v.variant, Machine: m,
		MaxRunTime: c.settings.Policy.Profiles[v.profile].MaxAge + JobTime,
		Orders:     cloud.Orders{Limits: v.limits, Slots: v.slots},
	})
	if err == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		v.exists, v.sent = time.Now(), time.Now()
		return true
	}
	if ctx.Err() != nil {
		return false // the next controller finds the VM, if there is one
	}
	level := c.log.Error
	if errors.Is(err, cloud.ErrNoCapacity) {
		level = c.log.Warn
	}
	level("VM not created", "vm", v.Name, "error", err)
	c.mu.Lock()
	c.block(v.candidate, err.Error())
	if errors.Is(err, cloud.ErrNoCapacity) {
		c.refused = append(c.refused, status.Refused{VM: v.Name, Profile: v.profile, Variant: v.variant, Machine: v.machine, At: time.Now()})
	}
	if errors.Is(err, cloud.ErrNotCreated) {
		defer c.mu.Unlock()
		c.forget(v)
		return false
	}
	v.turn(policy.Deleting, "its creation failed: "+err.Error())
	c.mu.Unlock()
	for {
		err := c.of(v).Delete(ctx, v.Ref)
		if err == nil {
			break
		}
		c.log.Error("VM not deleted after a failed creation", "vm", v.Name, "error", err)
		if !pause(ctx, failPause) {
			return false
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if errors.Is(err, cloud.ErrNoCapacity) {
		c.forget(v)
		return false
	}
	// It may exist although its creation failed. Then it counts for the limits until a list lacks it.
	v.exists, v.guarded, v.deleted = time.Now(), true, time.Now()
	return true
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// tend does one thing after the other for a VM, until the VM is gone.
func (c *Controller) tend(ctx context.Context, v *vm) {
	for ctx.Err() == nil {
		c.mu.Lock()
		if v.gone {
			c.mu.Unlock()
			return
		}
		do, wait := c.next(v, time.Now())
		c.mu.Unlock()
		if do == nil {
			select {
			case <-ctx.Done():
			case <-v.bell:
			case <-time.After(wait):
			}
			continue
		}
		call, cancel := context.WithTimeout(ctx, callTime)
		err := do(call)
		cancel()
		if err != nil && ctx.Err() == nil {
			c.log.Error("failed, trying again", "vm", v.Name, "error", err)
			pause(ctx, failPause)
		}
	}
}

// next chooses what to do for a VM now, or says how long there is nothing to do. The lock must be held.
func (c *Controller) next(v *vm, now time.Time) (do func(context.Context) error, wait time.Duration) {
	leads := c.leads()
	if v.phase == policy.Deleting && leads {
		look := v.doubt(now)
		switch {
		case !v.guarded && c.unclear(v):
			return nil, 5 * time.Second
		case !v.guarded && !look.IsZero():
			if wait := look.Sub(now); wait > 0 {
				return nil, wait
			}
			return func(ctx context.Context) error { return c.report(ctx, v) }, 0
		case !v.guarded:
			return func(ctx context.Context) error { return c.guard(ctx, v) }, 0
		case v.guarded && now.Sub(v.deleted) >= deleteAgain:
			return func(ctx context.Context) error { return c.delete(ctx, v) }, 0
		}
		return nil, 5 * time.Second
	}
	if leads && v.phase != policy.Deleting {
		for _, r := range v.runners {
			switch {
			case r.stopping:
				return func(ctx context.Context) error { _, err := c.takeAway(ctx, v, r); return err }, 0
			case r.ID == 0:
				return func(ctx context.Context) error { return c.register(ctx, v, r) }, 0
			}
		}
	}
	if leads && (v.changed || now.Sub(v.sent) >= signEvery) {
		return func(ctx context.Context) error { return c.send(ctx, v) }, 0
	}
	due := v.read.Add(restEvery)
	switch {
	case v.phase == policy.Starting:
		due = later(v.read.Add(readEvery), v.created.Add(firstRead))
	case v.answered < v.sentSeq, v.starts(now):
		due = v.read.Add(readEvery)
	}
	if wait := due.Sub(now); wait > 0 {
		return nil, min(wait, restEvery)
	}
	return func(ctx context.Context) error { return c.report(ctx, v) }, 0
}

// starts says whether a new runner is about to get its job. GitHub's own message about that may wait for the end of a long poll, so
// the VM knows it first.
func (v *vm) starts(now time.Time) bool {
	return slices.ContainsFunc(v.runners, func(r *runner) bool {
		return !r.busy && !r.stopping && now.Sub(r.Started) < startTime
	})
}

// register makes a runner known to GitHub.
func (c *Controller) register(ctx context.Context, v *vm, r *runner) error {
	id, config, err := r.queue.set.NewRunner(ctx, r.Name)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		// GitHub may have the runner although its answer was lost, so the next try needs another name.
		r.Name = v.Name + "-" + random(2)
		return err
	}
	r.ID, r.Config = id, config
	v.changed = true
	return nil
}

// send writes the complete orders.
func (c *Controller) send(ctx context.Context, v *vm) error {
	c.mu.Lock()
	v.changed = false
	v.seq++ // also after a failure: the call may have arrived
	orders := cloud.Orders{Seq: v.seq, Limits: v.limits, Slots: v.slots, Used: v.used}
	for _, r := range v.runners {
		if r.ID != 0 {
			orders.Runners = append(orders.Runners, r.Runner)
		}
	}
	c.mu.Unlock()
	err := c.of(v).Send(ctx, v.Ref, orders)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		v.changed = true
		return err
	}
	v.sent, v.sentSeq = time.Now(), orders.Seq
	if v.unanswered.IsZero() {
		v.unanswered = time.Now()
	}
	return nil
}

func (c *Controller) report(ctx context.Context, v *vm) error {
	c.mu.Lock()
	began := time.Now()
	v.read = began
	c.mu.Unlock()
	r, err := c.of(v).Report(ctx, v.Ref)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		return err
	}
	v.heard = began
	if r != nil {
		c.take(v, r)
	}
	if v.phase == policy.Ready && !v.unanswered.IsZero() && time.Since(v.unanswered) > answerTime {
		c.log.Error("the agent does not answer", "vm", v.Name)
		v.turn(policy.Broken, "the agent does not answer")
	}
	c.tell()
	return nil
}

// take reads a report. It may be older than what the controller knows from GitHub, so it only ever adds.
func (c *Controller) take(v *vm, r *cloud.Report) {
	c.account(time.Now())
	v.idleSince = later(v.idleSince, r.IdleSince)
	if v.phase == policy.Starting {
		v.phase = policy.Ready
		c.log.Info("VM ready", "vm", v.Name, "after", time.Since(v.created).Round(time.Second).String())
	}
	if r.Seq > v.answered {
		v.answered, v.unanswered = r.Seq, time.Now()
	}
	if v.answered >= v.sentSeq {
		v.unanswered = time.Time{}
	}
	v.measures = r.Measures
	for name, u := range r.Usage {
		c.used[name] = used{time.Now(), status.Usage(u)}
		if name == v.owes {
			v.owes = ""
		}
	}
	jobless := false
	for _, own := range slices.Clone(v.runners) {
		switch r.Runners[own.Name] {
		case cloud.Busy:
			c.gotJob(v, own)
		case cloud.Done:
			c.log.Info("runner done", "vm", v.Name, "runner", own.Name)
			// A short job can begin and end between two reports, but then the VM has been idle only since.
			jobless = jobless || !own.busy && !r.IdleSince.After(own.Started)
			v.drop(own)
		}
	}
	if r.Preempted && !v.preempted {
		v.preempted = true
		c.vmLost(v)
	}
	reason := r.Broken
	if jobless && reason == "" && c.settings.Policy.Profiles[v.profile].NoReuse {
		// The agent calls a VM broken after several such runners. This one gets no other, and its successor should not fail in the same way.
		reason = "its only runner ended without a job"
	}
	if v.phase == policy.Ready && (reason != "" || r.Preempted) {
		if r.Preempted {
			reason = "the cloud takes it back"
		}
		c.log.Error("the VM gets no more jobs", "vm", v.Name, "reason", reason)
		v.turn(policy.Broken, reason)
	}
}

// guard takes the runners of a VM away from GitHub before the VM is deleted. GitHub refuses if one has just got a job. Then the VM
// stays.
func (c *Controller) guard(ctx context.Context, v *vm) error {
	c.mu.Lock()
	runners := slices.Clone(v.runners)
	c.mu.Unlock()
	for _, r := range runners {
		busy, err := c.takeAway(ctx, v, r)
		if err != nil {
			return err
		}
		if busy {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.log.Info("the VM stays, it has just got a job", "vm", v.Name, "runner", r.Name)
			v.phase = v.before
			c.tell()
			return nil
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A runner that GitHub said has finished meanwhile is no obstacle, and new ones do not come in this phase.
	v.guarded = true
	return nil
}

// takeAway removes a runner from GitHub and from its VM, except if it has just got a job.
func (c *Controller) takeAway(ctx context.Context, v *vm, r *runner) (busy bool, err error) {
	c.mu.Lock()
	var set ScaleSet
	if r.queue != nil {
		set = r.queue.set
	}
	c.mu.Unlock()
	// Without a scale set there is nobody to ask: the fleet does not serve this repository any more, or cannot reach it. Nobody listens
	// there, so GitHub assigns no new jobs either.
	if r.ID != 0 && set != nil {
		err = set.RemoveRunner(ctx, r.ID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case errors.Is(err, github.ErrBusy):
		c.gotJob(v, r)
		return true, nil
	case err != nil:
		return false, err
	}
	v.drop(r)
	c.tell()
	return false, nil
}

func (c *Controller) delete(ctx context.Context, v *vm) error {
	if err := c.of(v).Delete(ctx, v.Ref); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v.deleted = time.Now()
	return nil
}
