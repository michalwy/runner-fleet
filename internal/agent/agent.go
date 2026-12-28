// Package agent runs on every VM. It starts and stops runners as the controller orders, and reports what they do.
package agent

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

const (
	// lonely is how long a VM without a job waits for a sign of the controller before it shuts itself down.
	lonely = 30 * time.Minute
	// tooMany runners in a row that ended without a job mean that the VM is broken.
	tooMany = 3
	// reportEvery joins changes that come close together.
	reportEvery = time.Second
	// goodbye is how long before the end of the VM the jobs are stopped. Until then they may still finish.
	goodbye = 30 * time.Second
	// usagesKept is of how many jobs that ended the report has the use. The controller may read it late, for example during an update.
	usagesKept = 50
)

// Mailbox is how the agent hears from the controller and answers. It never opens a connection to it.
type Mailbox interface {
	// Orders returns when there are newer orders than the last ones it returned, or with an error.
	Orders(ctx context.Context) (cloud.Orders, error)
	Report(ctx context.Context, r cloud.Report) error
	// Preempted returns when the cloud takes the VM back, and says when the VM will end.
	Preempted(ctx context.Context) (end time.Time, err error)
}

// Runtime runs each runner in a container of its own. A container stays until it is removed, also when it has ended.
type Runtime interface {
	// Prepare sets up the network of the runners. Nothing starts before it has worked.
	Prepare(ctx context.Context) error
	// List names the containers that exist, also after a restart of the agent.
	List(ctx context.Context) ([]string, error)
	Start(ctx context.Context, r cloud.Runner, limits cloud.JobLimits) error
	// Watch returns when the runner has ended. It calls busy when the runner has got its job, also if that was long ago.
	Watch(ctx context.Context, name string, busy func()) error
	// Interrupt lets a runner say goodbye to GitHub.
	Interrupt(ctx context.Context, name string) error
	Remove(ctx context.Context, name string) error
	// Usage returns what a runner has used until now or until its end, also after that, but not after Remove. Zero if nothing is known.
	Usage(name string) cloud.Usage
}

// Agent is the program on the VM.
type Agent struct {
	mailbox  Mailbox
	runtime  Runtime
	shutdown func() // ends the VM
	log      *slog.Logger

	mu       sync.Mutex
	report   cloud.Report
	heard    time.Time                // of the controller
	failures int                      // runners in a row that ended without a job
	measured []string                 // the runners in report.Usage, the oldest first
	starting map[string]chan struct{} // closed when the start is over, successful or not
	changed  chan struct{}
	watchers sync.WaitGroup
}

// New returns an agent. Shutdown is called at most once.
func New(m Mailbox, r Runtime, shutdown func(), log *slog.Logger) *Agent {
	return &Agent{
		mailbox: m, runtime: r, shutdown: shutdown, log: log, changed: make(chan struct{}, 1),
		starting: map[string]chan struct{}{},
		report:   cloud.Report{Measures: true, Runners: map[string]cloud.Status{}, Usage: map[string]cloud.Usage{}},
	}
}

// Run works until the context ends. The runners go on then, and the next agent finds them.
func (a *Agent) Run(ctx context.Context) {
	ctx, stop := context.WithCancel(ctx)
	defer a.watchers.Wait()
	defer stop()
	a.report.IdleSince, a.heard = time.Now().UTC(), time.Now()
	if err := Retry(ctx, a.log, "prepare", func() error { return a.start(ctx) }); err != nil {
		return
	}
	a.touch()
	var parts sync.WaitGroup
	defer parts.Wait()
	parts.Go(func() { a.write(ctx) })
	parts.Go(func() { a.waitForPreemption(ctx) })
	parts.Go(func() { a.watchLoneliness(ctx) })
	for ctx.Err() == nil {
		var orders cloud.Orders
		err := Retry(ctx, a.log, "orders", func() (err error) { orders, err = a.mailbox.Orders(ctx); return err })
		if err == nil {
			a.follow(ctx, orders)
		}
	}
}

// Retry repeats something until it works or the context ends.
func Retry(ctx context.Context, log *slog.Logger, what string, f func() error) error {
	for pause := time.Second; ; pause = min(2*pause, 10*time.Second) {
		err := f()
		if err == nil || ctx.Err() != nil {
			return ctx.Err()
		}
		log.Warn("failed, trying again", "what", what, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// start prepares the VM and takes over the runners of an earlier agent.
func (a *Agent) start(ctx context.Context) error {
	if err := a.runtime.Prepare(ctx); err != nil {
		return err
	}
	names, err := a.runtime.List(ctx)
	if err != nil {
		return err
	}
	for _, name := range names {
		a.log.Info("runner found", "runner", name)
		a.report.Runners[name] = cloud.Waiting
		a.watch(ctx, name)
	}
	return nil
}

// touch asks for a new report.
func (a *Agent) touch() {
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

func (a *Agent) write(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.changed:
		}
		_ = Retry(ctx, a.log, "report", func() error {
			a.mu.Lock()
			r := a.report
			r.Runners, r.Usage = maps.Clone(r.Runners), maps.Clone(r.Usage)
			a.mu.Unlock()
			return a.mailbox.Report(ctx, r)
		})
		select {
		case <-ctx.Done():
		case <-time.After(reportEvery):
		}
	}
}

// follow starts what is new in the orders and stops what is not in them any more.
func (a *Agent) follow(ctx context.Context, o cloud.Orders) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if o.Seq <= a.report.Seq {
		return
	}
	a.report.Seq, a.heard = o.Seq, time.Now()
	for name := range a.report.Runners {
		if !slices.ContainsFunc(o.Runners, func(r cloud.Runner) bool { return r.Name == name }) {
			// GitHub may have told the controller that the job is done before its runner has ended.
			a.measure(name)
			started := a.starting[name]
			delete(a.report.Runners, name)
			delete(a.starting, name)
			a.watchers.Go(func() { a.remove(ctx, name, started) })
		}
	}
	for _, r := range o.Runners {
		if _, known := a.report.Runners[r.Name]; known {
			continue
		}
		if a.report.Preempted {
			a.report.Runners[r.Name] = cloud.Done
			continue
		}
		a.report.Runners[r.Name] = cloud.Waiting
		started := make(chan struct{})
		a.starting[r.Name] = started
		a.watchers.Go(func() {
			a.log.Info("runner starts", "runner", r.Name)
			err := a.runtime.Start(ctx, r, o.Limits)
			close(started)
			if err != nil {
				a.ended(ctx, r.Name, err)
				return
			}
			a.watch(ctx, r.Name)
		})
	}
	a.touch()
}

// remove waits for the start, because a container that comes later would stay for ever.
func (a *Agent) remove(ctx context.Context, name string, started <-chan struct{}) {
	if started != nil {
		<-started
	}
	_ = Retry(ctx, a.log, "remove "+name, func() error { return a.runtime.Remove(ctx, name) })
}

// watch follows one runner to its end.
func (a *Agent) watch(ctx context.Context, name string) {
	a.watchers.Go(func() {
		err := a.runtime.Watch(ctx, name, func() { a.busy(name) })
		a.ended(ctx, name, err)
	})
}

func (a *Agent) busy(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.report.Runners[name] == cloud.Waiting {
		a.log.Info("runner has a job", "runner", name)
		a.report.Runners[name] = cloud.Busy
		a.failures = 0
		a.touch()
	}
}

// measure puts what a runner with a job has used into the report. The lock must be held, and the runner must still be in the report.
func (a *Agent) measure(name string) {
	used := a.runtime.Usage(name)
	if a.report.Runners[name] != cloud.Busy || used == (cloud.Usage{}) {
		return
	}
	a.log.Info("what the job used", "runner", name, "usage", used)
	a.report.Usage[name] = used
	a.measured = append(a.measured, name)
	if len(a.measured) > usagesKept {
		delete(a.report.Usage, a.measured[0])
		a.measured = a.measured[1:]
	}
}

func (a *Agent) ended(ctx context.Context, name string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	was, known := a.report.Runners[name]
	if ctx.Err() != nil || !known {
		return // the agent ends, or the runner was stopped by an order
	}
	a.log.Info("runner ended", "runner", name, "was", was, "error", err)
	a.measure(name)
	a.report.Runners[name] = cloud.Done
	switch {
	case was == cloud.Busy:
		if !a.hasJob() {
			a.report.IdleSince = time.Now().UTC()
		}
	case !a.report.Preempted:
		if a.failures++; a.failures >= tooMany {
			a.report.Broken = fmt.Sprintf("%d runners in a row ended without a job, the last one: %v", a.failures, err)
			a.log.Error("broken", "reason", a.report.Broken)
		}
	}
	a.touch()
}

func (a *Agent) hasJob() bool {
	for _, s := range a.report.Runners {
		if s == cloud.Busy {
			return true
		}
	}
	return false
}

// waitForPreemption uses the seconds before the end of a Spot VM: runners that stop politely tell GitHub, which would need
// almost 10 minutes to notice it alone.
func (a *Agent) waitForPreemption(ctx context.Context) {
	var end time.Time
	if Retry(ctx, a.log, "preemption", func() (err error) { end, err = a.mailbox.Preempted(ctx); return err }) != nil {
		return
	}
	a.log.Warn("the cloud takes this VM back", "at", end)
	a.mu.Lock()
	a.report.Preempted = true
	a.mu.Unlock()
	a.touch()
	a.interrupt(ctx, cloud.Waiting) // they must not get a job any more
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(end.Add(-goodbye))):
		a.interrupt(ctx, cloud.Waiting, cloud.Busy)
	}
}

// interrupt stops the runners in some states politely.
func (a *Agent) interrupt(ctx context.Context, which ...cloud.Status) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for name, s := range a.report.Runners {
		if !slices.Contains(which, s) {
			continue
		}
		a.watchers.Go(func() {
			if err := a.runtime.Interrupt(ctx, name); err != nil {
				a.log.Warn("runner not stopped", "runner", name, "error", err)
			}
		})
	}
}

// watchLoneliness ends the VM when nobody seems to know about it any more.
func (a *Agent) watchLoneliness(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		a.mu.Lock()
		alone := !a.hasJob() && time.Since(a.heard) >= lonely && time.Since(a.report.IdleSince) >= lonely
		a.mu.Unlock()
		if alone {
			a.log.Warn("no job and no sign of the controller, shutting down", "for", lonely.String())
			a.interrupt(ctx, cloud.Waiting, cloud.Busy)
			a.shutdown()
			return
		}
	}
}
