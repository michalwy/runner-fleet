package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/actions/scaleset"
)

type trial struct {
	rec    *recorder
	github *githubREST
	sets   *scaleset.Client
	cloud  *compute
	mail   *mailbox
	subnet string

	rounds       int     // of the mailbox
	scale        float64 // 1; smaller in the tests, where nothing real has to happen
	runnerNumber atomic.Int64
}

func (t *trial) scaled(d time.Duration) time.Duration { return time.Duration(float64(d) * t.scale) }

// attempts runs trials and collects their errors. One that fails does not stop the others.
type attempts struct {
	t    *trial
	mu   sync.Mutex
	errs []error
}

func (a *attempts) try(ctx context.Context, name string, f func(context.Context) error) bool {
	a.t.rec.event("trial-start", fields{"trial": name})
	defer a.t.rec.event("trial-end", fields{"trial": name})
	err := f(ctx)
	if err != nil {
		a.t.rec.event("trial-failed", fields{"trial": name, "error": err.Error()})
		a.mu.Lock()
		a.errs = append(a.errs, fmt.Errorf("%s: %w", name, err))
		a.mu.Unlock()
	}
	return err == nil
}

// prepare refuses a public repository and removes what an earlier run left.
func (t *trial) prepare(ctx context.Context) error {
	private, err := t.github.isPrivate(ctx)
	if err != nil {
		return err
	}
	if !private {
		return errors.New("the test repository is public; the trial runs jobs of a private one only")
	}
	return wrap("before the start", t.cleanup(ctx))
}

// first tries the assumptions of the design.
func (t *trial) first(ctx context.Context) error {
	if err := t.prepare(ctx); err != nil {
		return err
	}
	a := &attempts{t: t}
	// Without a runner: needs no VM and mostly waits, so it runs beside everything else.
	alone, stopAlone := context.WithCancel(ctx)
	defer stopAlone()
	var background sync.WaitGroup
	background.Go(func() { a.try(alone, "no-runner", t.trialNoRunner) })
	background.Go(func() { a.try(ctx, "capacity", t.trialCapacity) })

	if a.try(ctx, "vm", t.startVM) {
		var both sync.WaitGroup
		both.Go(func() { a.try(ctx, "mailbox", t.trialMailbox) })
		both.Go(func() { a.try(ctx, "late-runner", t.trialLateRunners) })
		both.Wait()
		a.try(ctx, "mailbox-sizes", t.trialSizes)
		a.try(ctx, "lost-jobs", t.trialLostJobs)
		a.try(ctx, "vm-gone", t.trialVMGone)
	}
	stopAlone()
	background.Wait()
	return errors.Join(a.errs...)
}

// second asks what the first run left open: whether GitHub can learn sooner that a job is lost.
func (t *trial) second(ctx context.Context) error {
	if err := t.prepare(ctx); err != nil {
		return err
	}
	a := &attempts{t: t}
	if a.try(ctx, "vm", t.startVM) {
		// Nothing else may send orders during these two.
		a.try(ctx, "reports", t.trialReports)
		a.try(ctx, "mailbox-sizes", t.trialSizes)
		var all sync.WaitGroup
		for _, way := range []string{"interrupted", "removed-by-client", "removed-by-rest"} {
			all.Go(func() {
				a.try(ctx, way, func(ctx context.Context) error { return t.trialSoonerKnown(ctx, way) })
			})
		}
		all.Wait()
	}
	return errors.Join(a.errs...)
}

// third repeats the polite stop, which the second run did not really try: the runner ignored the signal.
func (t *trial) third(ctx context.Context) error {
	if err := t.prepare(ctx); err != nil {
		return err
	}
	a := &attempts{t: t}
	if a.try(ctx, "vm", t.startVM) {
		a.try(ctx, "interrupted", func(ctx context.Context) error { return t.trialSoonerKnown(ctx, "interrupted") })
	}
	return errors.Join(a.errs...)
}

// trialSoonerKnown loses the runner of a job in one way and measures how long GitHub takes to notice it.
//   - interrupted: a polite stop, then the kill 25 seconds later; a Spot VM has 30 seconds of notice
//   - removed-by-client, removed-by-rest: a kill, then the runner is removed from GitHub through one of the two APIs
func (t *trial) trialSoonerKnown(ctx context.Context, way string) error {
	s, err := t.newSet(ctx, way, 1)
	if err != nil {
		return err
	}
	defer func() { t.logError("close "+s.name, s.close(context.WithoutCancel(ctx))) }()
	id, err := t.github.dispatch(ctx, "lost-one.yml", map[string]string{"label": s.name})
	if err != nil {
		return err
	}
	if err := s.wait(ctx, assigned); err != nil {
		return err
	}
	if err := s.startRunners(ctx, 1); err != nil {
		return err
	}
	jobs, err := t.waitJobs(ctx, id, func(j map[string]job) bool { return j["one"].Status == "in_progress" })
	if err != nil {
		return err
	}
	lost, runner := jobs["one"], jobs["one"].RunnerName
	if err := sleep(ctx, t.scaled(20*time.Second)); err != nil {
		return err
	}
	result := fields{}
	defer func() { t.rec.result(way, result) }()
	kill := func(o *orders) { o.Kill = append(o.Kill, runner) }
	begin := time.Now()
	if way == "interrupted" {
		if _, err := t.mail.send(ctx, func(o *orders) { o.Interrupt = append(o.Interrupt, runner) }); err != nil {
			return err
		}
		if err := sleep(ctx, time.Until(begin.Add(t.scaled(25*time.Second)))); err != nil {
			return err
		}
		if _, err := t.mail.send(ctx, kill); err != nil {
			return err
		}
	} else {
		if _, err := t.mail.send(ctx, kill); err != nil {
			return err
		}
		if err := sleep(ctx, t.scaled(5*time.Second)); err != nil {
			return err
		}
		if way == "removed-by-client" {
			err = t.sets.RemoveRunner(ctx, s.lastID)
		} else {
			err = t.github.removeRunner(ctx, s.lastID)
		}
		result["removal"] = outcome(err)
	}
	limit, cancel := context.WithTimeout(ctx, t.scaled(15*time.Minute))
	defer cancel()
	r, err := t.finished(limit, id, 1)
	if err != nil {
		result["conclusion"] = "not noticed: " + err.Error()
		return nil
	}
	result["noticed_after_s"], result["conclusion"] = seconds(time.Since(begin)), r.Conclusion
	for _, m := range s.messages() {
		if m.kind == scaleset.MessageTypeJobCompleted {
			result["message_after_s"], result["message_result"] = seconds(m.at.Sub(begin)), m.result
		}
	}

	again := t.github.rerunJob(ctx, lost.ID)
	result["repeat"] = outcome(again)
	if again != nil {
		return nil
	}
	if err := s.startRunners(ctx, 1); err != nil {
		return err
	}
	r, err = t.finished(limit, id, 2)
	result["repeated_conclusion"] = r.Conclusion
	return err
}

func (t *trial) startVM(ctx context.Context) error {
	items, err := t.mail.items(orders{Runners: map[string]string{}})
	if err != nil {
		return err
	}
	begin := time.Now()
	if err := t.cloud.create(ctx, t.subnet, items); err != nil {
		return fmt.Errorf("create: %w", err)
	}
	created := time.Since(begin)
	booting, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	every := t.scaled(6 * time.Second)
	_, err = t.mail.waitFor(booting, every, func(*report) bool { return true })
	agent := time.Since(begin)
	if err == nil {
		_, err = t.mail.waitFor(booting, every, func(r *report) bool { return r.Ready })
	}
	if err != nil {
		if out, serialErr := t.cloud.serialOutput(ctx); serialErr == nil {
			t.rec.event("serial-output", fields{"end": out[max(0, len(out)-4000):]})
		}
		return fmt.Errorf("the agent did not get ready: %w", err)
	}
	t.rec.result("vm_start", fields{
		"created_s": seconds(created), "agent_s": seconds(agent), "runner_installed_s": seconds(time.Since(begin)),
	})
	return nil
}

// trialNoRunner lets one job wait for a runner that never comes and records what GitHub does with it.
func (t *trial) trialNoRunner(ctx context.Context) error {
	always := context.WithoutCancel(ctx)
	s, err := t.newSet(ctx, "no-runner", 1)
	if err != nil {
		return err
	}
	begin := time.Now()
	id, err := t.github.dispatch(ctx, "one.yml", map[string]string{"label": s.name, "seconds": "1"})
	if err != nil {
		return err
	}
	_ = s.wait(ctx, func(scaleset.RunnerScaleSetStatistic, []message) bool { return false }) // until the others are done
	var history []fields
	for _, m := range s.messages() {
		history = append(history, fields{"after_s": seconds(m.at.Sub(begin)), "kind": m.kind, "result": m.result})
	}
	last, err := t.github.run(always, id)
	t.rec.result("no_runner", fields{
		"watched_s": seconds(time.Since(begin)), "messages": history, "run_status": last.Status, "run_conclusion": last.Conclusion,
	})
	if last.Status != "completed" {
		err = errors.Join(err, wrap("cancel", t.github.cancel(always, id)))
	}
	return errors.Join(err, s.close(always))
}

// trialCapacity reports that there is no room, waits, and reports room.
func (t *trial) trialCapacity(ctx context.Context) error {
	s, err := t.newSet(ctx, "capacity", 0)
	if err != nil {
		return err
	}
	id, err := t.github.dispatch(ctx, "one.yml", map[string]string{"label": s.name, "seconds": "1"})
	if err != nil {
		return err
	}
	full := t.scaled(3 * time.Minute)
	waiting, cancel := context.WithTimeout(ctx, full)
	early := s.wait(waiting, assigned) == nil
	cancel()
	before := len(s.messages())
	r, err := t.github.run(ctx, id)
	if err != nil {
		return err
	}
	result := fields{
		"no_room_for_s": seconds(full), "assigned_without_room": early, "messages_without_room": before, "run_status_without_room": r.Status,
	}
	s.setCapacity(1)
	begin := time.Now()
	waiting, cancel = context.WithTimeout(ctx, full)
	if err := s.wait(waiting, assigned); err != nil {
		result["assigned_after_room"] = "never: " + err.Error()
	} else {
		result["assigned_after_room_s"] = seconds(time.Since(begin))
	}
	cancel()
	t.rec.result("capacity", result)
	return errors.Join(wrap("cancel", t.github.cancel(ctx, id)), s.close(ctx))
}

// trialLateRunners starts the runner of a job some time after GitHub assigned the job to the scale set.
func (t *trial) trialLateRunners(ctx context.Context) error {
	delays := []time.Duration{0, 30 * time.Second, 60 * time.Second, 90 * time.Second, 2 * time.Minute, 5 * time.Minute}
	results := make([]fields, len(delays))
	errs := make([]error, len(delays))
	var wg sync.WaitGroup
	for i, delay := range delays {
		wg.Go(func() { results[i], errs[i] = t.lateRunner(ctx, delay) })
	}
	wg.Wait()
	t.rec.result("late_runner", results)
	return errors.Join(errs...)
}

func (t *trial) lateRunner(ctx context.Context, delay time.Duration) (fields, error) {
	result := fields{"delay_s": seconds(delay)}
	s, err := t.newSet(ctx, fmt.Sprintf("late-%d", int(delay.Seconds())), 1)
	if err != nil {
		return result, err
	}
	defer func() { t.logError("close "+s.name, s.close(context.WithoutCancel(ctx))) }()
	begin := time.Now()
	id, err := t.github.dispatch(ctx, "one.yml", map[string]string{"label": s.name, "seconds": "5"})
	if err != nil {
		return result, err
	}
	if err := s.wait(ctx, assigned); err != nil {
		return result, err
	}
	taken := time.Now()
	result["assigned_after_dispatch_s"] = seconds(taken.Sub(begin))
	if err := sleep(ctx, t.scaled(delay)); err != nil {
		return result, err
	}
	ordered := time.Now()
	if err := s.startRunners(ctx, 1); err != nil {
		return result, err
	}
	limit, cancel := context.WithTimeout(ctx, t.scaled(12*time.Minute))
	defer cancel()
	r, err := t.finished(limit, id, 1)
	for _, m := range s.messages() {
		if m.kind == scaleset.MessageTypeJobStarted && result["started_after_assigned_s"] == nil {
			result["started_after_assigned_s"] = seconds(m.at.Sub(taken))
			result["started_after_order_s"] = seconds(m.at.Sub(ordered))
		}
	}
	result["times_assigned"] = count(s.messages(), scaleset.MessageTypeJobAssigned)
	result["times_completed"] = count(s.messages(), scaleset.MessageTypeJobCompleted)
	result["conclusion"] = r.Conclusion
	if err != nil {
		result["conclusion"] = "not finished: " + err.Error()
		return result, wrap("cancel", t.github.cancel(context.WithoutCancel(ctx), id))
	}
	return result, nil
}

// trialLostJobs kills two runners of a run and tries every way to repeat their jobs.
func (t *trial) trialLostJobs(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Minute) // leaves time for the last trial
	defer cancel()
	s, err := t.newSet(ctx, "lost", 10)
	if err != nil {
		return err
	}
	defer func() { t.logError("close "+s.name, s.close(context.WithoutCancel(ctx))) }()
	following, stop := context.WithCancel(ctx)
	defer stop()
	go func() { t.logError("follow "+s.name, s.follow(following)) }()

	id, err := t.github.dispatch(ctx, "lost.yml", map[string]string{"label": s.name})
	if err != nil {
		return err
	}
	jobs, err := t.waitJobs(ctx, id, func(j map[string]job) bool {
		return j["lost-1"].Status == "in_progress" && j["lost-2"].Status == "in_progress" &&
			j["keeper"].Status == "in_progress" && j["real-failure"].Status == "completed"
	})
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	victims := []string{jobs["lost-1"].RunnerName, jobs["lost-2"].RunnerName}
	if victims[0] == "" || victims[1] == "" {
		return errors.New("GitHub does not say which runner has the job")
	}
	// Give the jobs a moment, so that they are lost in the middle and not at their start.
	if err := sleep(ctx, t.scaled(20*time.Second)); err != nil {
		return err
	}
	if _, err := t.mail.send(ctx, func(o *orders) { o.Kill = append(o.Kill, victims...) }); err != nil {
		return err
	}
	killed := time.Now()
	t.rec.event("killed", fields{"runners": victims})

	result := fields{}
	defer func() { t.rec.result("lost_jobs", result) }()
	jobs, err = t.waitJobs(ctx, id, func(j map[string]job) bool {
		return j["lost-1"].Status == "completed" && j["lost-2"].Status == "completed"
	})
	if err != nil {
		return fmt.Errorf("loss: %w", err)
	}
	result["noticed_after_s"] = seconds(time.Since(killed))
	result["conclusions"] = []string{jobs["lost-1"].Conclusion, jobs["lost-2"].Conclusion}
	for _, v := range victims {
		s.forget(v)
	}
	first, second := jobs["lost-1"], jobs["lost-2"]
	failure := jobs["real-failure"]

	result["1_repeat_while_run_goes_on"] = outcome(t.github.rerunJob(ctx, first.ID))
	if _, err := t.mail.send(ctx, func(o *orders) { o.Release = true }); err != nil {
		return err
	}
	if _, err := t.finished(ctx, id, 1); err != nil {
		return err
	}
	result["2_repeat_first_after_the_run"] = outcome(t.github.rerunJob(ctx, first.ID))
	result["3_repeat_second_at_once"] = outcome(t.github.rerunJob(ctx, second.ID))
	if _, err := t.finished(ctx, id, 2); err != nil {
		return err
	}
	if jobs, err = t.github.jobs(ctx, id); err != nil {
		return err
	}
	result["attempt_2"] = summary(jobs)
	again := t.github.rerunJob(ctx, second.ID)
	result["4_repeat_second_by_its_old_id"] = outcome(again)
	if again != nil {
		newID := jobs["lost-2"].ID
		result["second_has_a_new_id"] = newID != second.ID && newID != 0
		again = t.github.rerunJob(ctx, newID)
		result["5_repeat_second_by_its_new_id"] = outcome(again)
	}
	if again == nil {
		if _, err := t.finished(ctx, id, 3); err != nil {
			return err
		}
		if jobs, err = t.github.jobs(ctx, id); err != nil {
			return err
		}
		result["attempt_3"] = summary(jobs)
	}
	now := jobs["real-failure"]
	result["real_failure_was_repeated"] = !now.StartedAt.Equal(failure.StartedAt)
	return nil
}

// trialVMGone deletes the VM under a running job, as the cloud does with a Spot VM.
func (t *trial) trialVMGone(ctx context.Context) error {
	s, err := t.newSet(ctx, "vm-gone", 1)
	if err != nil {
		return err
	}
	defer func() { t.logError("close "+s.name, s.close(context.WithoutCancel(ctx))) }()
	id, err := t.github.dispatch(ctx, "one.yml", map[string]string{"label": s.name, "seconds": "3000"})
	if err != nil {
		return err
	}
	if err := s.wait(ctx, assigned); err != nil {
		return err
	}
	if err := s.startRunners(ctx, 1); err != nil {
		return err
	}
	if _, err := t.waitJobs(ctx, id, func(j map[string]job) bool { return j["one"].Status == "in_progress" }); err != nil {
		return err
	}
	if err := sleep(ctx, t.scaled(20*time.Second)); err != nil {
		return err
	}
	begin := time.Now()
	if err := t.cloud.delete(ctx, vmName); err != nil {
		return fmt.Errorf("delete the VM: %w", err)
	}
	deleted := time.Since(begin)
	limit, cancel := context.WithTimeout(ctx, t.scaled(20*time.Minute))
	defer cancel()
	r, err := t.finished(limit, id, 1)
	result := fields{"deleted_s": seconds(deleted), "noticed_after_s": seconds(time.Since(begin)), "conclusion": r.Conclusion}
	if err != nil {
		result["conclusion"] = "not noticed: " + err.Error()
	}
	for _, m := range s.messages() {
		if m.kind == scaleset.MessageTypeJobCompleted {
			result["message_after_s"], result["message_result"] = seconds(m.at.Sub(begin)), m.result
		}
	}
	t.rec.result("vm_gone", result)
	return nil
}

func (t *trial) waitJobs(ctx context.Context, runID int64, ok func(map[string]job) bool) (map[string]job, error) {
	for {
		jobs, err := t.github.jobs(ctx, runID)
		if err != nil {
			return nil, err
		}
		if ok(jobs) {
			return jobs, nil
		}
		if err := sleep(ctx, t.scaled(5*time.Second)); err != nil {
			return nil, err
		}
	}
}

// finished waits for the end of one attempt of a run.
func (t *trial) finished(ctx context.Context, runID int64, attempt int) (run, error) {
	for {
		r, err := t.github.run(ctx, runID)
		if err != nil || r.RunAttempt >= attempt && r.Status == "completed" {
			return r, err
		}
		if err := sleep(ctx, t.scaled(5*time.Second)); err != nil {
			return r, err
		}
	}
}

// cleanup removes everything that a run can leave behind and fails if something stays.
func (t *trial) cleanup(ctx context.Context) error {
	vms, _, err := t.cloud.leftovers(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range vms {
		errs = append(errs, wrap("delete VM", t.cloud.delete(ctx, name)))
	}
	vms, disks, err := t.cloud.leftovers(ctx)
	if errs = append(errs, err); len(vms)+len(disks) > 0 {
		errs = append(errs, fmt.Errorf("still in the cloud: VMs %v, disks %v", vms, disks))
	}
	errs = append(errs, t.removeSets(ctx))
	runners, err := t.github.runners(ctx)
	errs = append(errs, err)
	t.rec.event("cleaned", fields{"vms": len(vms), "disks": len(disks), "registered_runners": len(runners)})
	return errors.Join(errs...)
}

func (t *trial) logError(what string, err error) {
	if err != nil {
		t.rec.event("error", fields{"doing": what, "error": err.Error()})
	}
}

func outcome(err error) string {
	if err == nil {
		return "accepted"
	}
	return "refused: " + err.Error()
}

func summary(jobs map[string]job) map[string]string {
	m := map[string]string{}
	for name, j := range jobs {
		m[name] = fmt.Sprintf("attempt %d, %s", j.RunAttempt, j.Conclusion)
	}
	return m
}

func count(ms []message, kind scaleset.MessageType) int {
	n := 0
	for _, m := range ms {
		if m.kind == kind {
			n++
		}
	}
	return n
}
