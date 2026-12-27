package controller_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/pretend"
)

// machine returns the VM where a job runs.
func (f *fleet) machine(j *pretend.Job) *pretend.Machine {
	f.t.Helper()
	f.world.GitHub.Lock()
	runner := j.Runner
	f.world.GitHub.Unlock()
	for _, m := range f.world.Google.All() {
		if strings.HasPrefix(runner, m.Name+"-") {
			return m
		}
	}
	f.t.Fatalf("%s runs nowhere", j.Name)
	return nil
}

func (f *fleet) retries(n int) {
	f.settings.MaxRetries["fleet"] = n
}

func TestLostJobIsRepeated(t *testing.T) {
	for name, take := range map[string]func(*pretend.Machine){
		"with a notice": (*pretend.Machine).Preempt, "without": (*pretend.Machine).Vanish,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				f.start()
				j := f.world.GitHub.Queue("test", "fleet", 10*time.Minute)
				time.Sleep(5 * time.Minute)
				take(f.machine(j))
				f.succeeded(f.check(1, 2*time.Hour))
				if j.Attempts != 2 {
					t.Errorf("%d attempts", j.Attempts)
				}
				if n := len(f.status().Taken); n != 1 {
					t.Errorf("%d VMs taken", n)
				}
				if s := f.status().Queues[0].Totals; s.Lost != 1 || s.Repeated != 1 || s.GivenUp != 0 {
					t.Errorf("%+v", s)
				}
			})
		})
	}
}

func TestRealFailureIsNotRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		broken := &pretend.Job{Name: "broken", Label: "fleet", Duration: 5 * time.Minute, Fails: true}
		long := &pretend.Job{Name: "long", Label: "fleet", Duration: 40 * time.Minute}
		good := &pretend.Job{Name: "good", Label: "fleet", Duration: 5 * time.Minute}
		f.world.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{broken, long, good}})
		time.Sleep(20 * time.Minute)
		f.machine(long).Vanish() // the other one had failed there long before
		f.check(3, 3*time.Hour)
		if broken.Attempts != 1 || good.Attempts != 1 || long.Attempts != 2 || long.Result != "succeeded" {
			t.Errorf("attempts: broken %d, good %d, long %d, which has %s", broken.Attempts, good.Attempts, long.Attempts, long.Result)
		}
	})
}

// Next to a real failure GitHub can only repeat one job after the other.
func TestManyLostNextToAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		jobs := []*pretend.Job{{Name: "broken", Label: "fleet", Duration: time.Minute, Fails: true}}
		for i := range 3 {
			jobs = append(jobs, &pretend.Job{Name: fmt.Sprint("long-", i), Label: "fleet", Duration: 30 * time.Minute})
		}
		f.world.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: jobs})
		time.Sleep(15 * time.Minute)
		for _, j := range jobs[1:] {
			f.machine(j).Vanish()
		}
		f.check(4, 5*time.Hour)
		for i, j := range jobs {
			if want := min(i, 1) + 1; j.Attempts != want || (j.Result == "succeeded") != (i > 0) {
				t.Errorf("%s: %d attempts, %s", j.Name, j.Attempts, j.Result)
			}
		}
	})
}

func TestMatrixIsRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		var jobs []*pretend.Job
		for i := range 4 {
			jobs = append(jobs, &pretend.Job{Name: fmt.Sprintf("test (%d)", i), Label: "fleet", Duration: 30 * time.Minute})
		}
		f.world.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: jobs, FailFast: true})
		time.Sleep(10 * time.Minute)
		f.machine(jobs[0]).Vanish()
		f.succeeded(f.check(4, 3*time.Hour))
	})
}

func TestCancelledRunIsNotRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		j := f.world.GitHub.Queue("test", "fleet", 30*time.Minute)
		time.Sleep(5 * time.Minute)
		f.machine(j).Vanish()
		time.Sleep(time.Minute)
		f.world.GitHub.Cancel(j)
		f.check(1, 2*time.Hour)
		if j.Attempts != 1 {
			t.Errorf("%d attempts", j.Attempts)
		}
	})
}

// A job that is lost each time is given up. The later attempts get a VM that nobody takes back.
func TestJobIsGivenUp(t *testing.T) {
	for _, retries := range []int{0, 3} {
		t.Run(fmt.Sprint(retries), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				f.retries(retries)
				f.start()
				j := f.world.GitHub.Queue("test", "fleet", 30*time.Minute)
				var spot []bool
				for range 5 * 60 {
					time.Sleep(time.Minute)
					f.world.GitHub.Lock()
					running := j.Status == "running" && time.Since(j.Started) > 2*time.Minute && len(spot) < j.Attempts
					f.world.GitHub.Unlock()
					if running {
						m := f.machine(j)
						spot = append(spot, m.Spot)
						m.Vanish()
					}
				}
				f.check(1, 0)
				if want := []bool{true, true, false, false}[:retries+1]; !slices.Equal(spot, want) {
					t.Errorf("lost on Spot VMs: %v, want %v", spot, want)
				}
				if s := f.status().Queues[0].Totals; j.Result != "failed" || s.Repeated != retries || s.GivenUp != 1 {
					t.Errorf("%s: %+v", j.Result, s)
				}
			})
		})
	}
}

func TestLossAroundARestart(t *testing.T) {
	for _, test := range []struct {
		name      string
		stop      time.Duration // after the loss
		restart   time.Duration // after that
		secretive bool
		attempts  int
	}{
		{"lost without a controller", -time.Minute, 5 * time.Minute, false, 2},
		{"GitHub noticed it without a controller", -time.Minute, 30 * time.Minute, false, 2},
		{"the first controller knew it", time.Minute, time.Minute, false, 2},
		{"not allowed to ask the cloud", -time.Minute, 5 * time.Minute, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				stop := f.start()
				broken := &pretend.Job{Name: "broken", Label: "fleet", Duration: time.Minute, Fails: true}
				long := &pretend.Job{Name: "long", Label: "fleet", Duration: 30 * time.Minute}
				f.world.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{broken, long}})
				time.Sleep(10 * time.Minute)
				time.AfterFunc(5*time.Minute, f.machine(long).Preempt)
				time.Sleep(5*time.Minute + test.stop)
				_ = stop()
				f.world.Google.Lock()
				f.world.Google.Secretive = test.secretive
				f.world.Google.Unlock()
				time.Sleep(test.restart)
				f.start()
				f.check(2, 3*time.Hour)
				if long.Attempts != test.attempts || broken.Attempts != 1 {
					t.Errorf("attempts: long %d, broken %d; want %d and 1", long.Attempts, broken.Attempts, test.attempts)
				}
			})
		})
	}
}

// GitHub says that a job failed before the controller has taken over its VM after a restart, and then the VM is gone.
func TestLossOnAVMNotKnownYet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var silent atomic.Bool
		f := newFleet(t, func(r *http.Request) pretend.Trouble {
			if silent.Load() && strings.HasSuffix(r.URL.Path, "/getGuestAttributes") {
				return pretend.Refused
			}
			return pretend.None
		})
		stop := f.start()
		j := f.world.GitHub.Queue("test", "fleet", 30*time.Minute)
		time.Sleep(10 * time.Minute)
		silent.Store(true)
		_ = stop()
		f.start()
		time.Sleep(20 * time.Second)
		f.machine(j).Preempt()
		time.Sleep(time.Minute)
		silent.Store(false)
		f.succeeded(f.check(1, 3*time.Hour))
		if j.Attempts != 2 {
			t.Errorf("%d attempts, want 2", j.Attempts)
		}
	})
}
