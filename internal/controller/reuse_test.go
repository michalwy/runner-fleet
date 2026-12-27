package controller_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

// newOneJobFleet has one new VM for each job, and repeats nothing.
func newOneJobFleet(t *testing.T) *fleet {
	f := newFleet(t, nil)
	f.profile("fleet", func(p *policy.Profile) { p.Slots, p.NoReuse = 1, true })
	f.settings.MaxRetries["fleet"] = 0
	return f
}

// eachItsOwn checks that no VM had two jobs.
func (f *fleet) eachItsOwn(jobs []pretend.Job) {
	f.t.Helper()
	had := map[string]string{}
	for _, j := range jobs {
		vm := j.Runner[:max(0, strings.LastIndex(j.Runner, "-"))]
		if other, ok := had[vm]; ok {
			f.t.Errorf("%s and %s were both on %s", other, j.Name, vm)
		}
		had[vm] = j.Name
	}
}

func TestOneJobForEachVM(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newOneJobFleet(t)
		f.settings.Policy.SoftMaxVMs, f.settings.Policy.SoftMaxWait = 1, time.Hour
		f.profile("fleet", func(p *policy.Profile) { p.WaitForSlot = policy.Forever })
		f.start()
		f.queue(6, 4*time.Minute) // more than max_vms
		time.Sleep(12 * time.Minute)
		f.queue(1, time.Second)
		time.Sleep(10 * time.Minute)
		f.queue(1, 4*time.Minute)
		jobs := f.check(8, 30*time.Minute)
		f.succeeded(jobs)
		f.eachItsOwn(jobs)
		if n := len(f.machines()); n != 8 {
			t.Errorf("%d VMs for 8 jobs", n)
		}
		for _, m := range f.machines() {
			if life := m.Gone.Sub(m.Created); life > 8*time.Minute {
				t.Errorf("%s lived for %s, so it waited for another job", m.Name, life)
			}
		}
		if n := f.mostVMs(); n != 4 {
			t.Errorf("%d VMs at once, want 4: nothing waits at the soft limit", n)
		}
	})
}

// A new controller must know which VMs had their job.
func TestOneJobForEachVMWithRestarts(t *testing.T) {
	for after := 10 * time.Second; after <= 8*time.Minute; after += 10 * time.Second {
		t.Run(after.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newOneJobFleet(t)
				stop := f.start()
				for i := range 3 {
					f.world.GitHub.Queue(fmt.Sprintf("job-%d", i), "fleet", time.Duration(1+i)*time.Minute)
				}
				time.Sleep(after)
				_ = stop()
				f.queue(2, 2*time.Minute)
				time.Sleep(20 * time.Second)
				f.start()
				jobs := f.check(5, 40*time.Minute)
				f.succeeded(jobs)
				f.eachItsOwn(jobs)
			})
		})
	}
}

// The setting is turned on while a VM is there that had jobs before.
func TestOneJobTurnedOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.profile("fleet", func(p *policy.Profile) { p.Slots = 1 })
		stop := f.start()
		f.queue(1, time.Minute)
		time.Sleep(4 * time.Minute)
		_ = stop()
		if n := len(f.world.Google.VMs()); n != 1 {
			t.Fatalf("%d VMs, want one that is still warm", n)
		}
		f.profile("fleet", func(p *policy.Profile) { p.NoReuse = true })
		f.queue(1, time.Minute)
		f.start()
		jobs := f.check(2, 30*time.Minute)
		f.succeeded(jobs)
		f.eachItsOwn(jobs)
	})
}

// A runner that ends without a job leaves no VM that waits, and not one new VM after the other.
func TestOneJobAndBadRunners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newOneJobFleet(t)
		begin := time.Now()
		f.badStart = func() bool { return time.Since(begin) < 30*time.Minute }
		f.start()
		f.queue(1, time.Minute)
		jobs := f.check(1, 2*time.Hour)
		f.succeeded(jobs)
		if n := len(f.machines()); n > 15 {
			t.Errorf("%d VMs in half an hour, although none of them worked", n)
		}
	})
}

// Without repeating, a job that is lost with its VM stays a failure.
func TestOneJobIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newOneJobFleet(t)
		f.start()
		f.queue(1, 10*time.Minute)
		time.Sleep(4 * time.Minute)
		f.machines()[0].Preempt()
		jobs := f.check(1, time.Hour)
		if jobs[0].Result != "failed" || jobs[0].Attempts != 1 || len(f.machines()) != 1 {
			t.Errorf("%s after %d attempts on %d VMs", jobs[0].Result, jobs[0].Attempts, len(f.machines()))
		}
	})
}
