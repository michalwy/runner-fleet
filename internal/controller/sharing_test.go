package controller_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func (f *fleet) queueIn(repo, label string, n int, d time.Duration) (jobs []*pretend.Job) {
	for i := range n {
		jobs = append(jobs, f.world.GitHub.QueueIn(repo, fmt.Sprintf("%s-%d", repo, i), label, d))
	}
	return jobs
}

func waits(jobs []pretend.Job, repo string) (all []time.Duration) {
	for _, j := range jobs {
		if j.Repo == repo {
			all = append(all, j.Started.Sub(j.Queued))
		}
	}
	slices.Sort(all)
	return all
}

func TestRepositoriesShareVMs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.serve("example/api", 0, "fleet", "release")
		stop := f.start()
		f.queueIn("example/app", "fleet", 1, 10*time.Minute)
		f.queueIn("example/api", "fleet", 1, 10*time.Minute)
		f.queueIn("example/api", "release", 1, 10*time.Minute)
		time.Sleep(4 * time.Minute)
		_ = stop() // the next one must know whose the runners are
		f.start()
		time.Sleep(3 * time.Minute)
		s := f.status()
		for _, q := range s.Queues {
			if q.Running != 1 || q.Waiting != 0 {
				t.Errorf("%+v", q)
			}
		}
		f.succeeded(f.check(3, time.Hour))
		types := map[string]int{}
		for _, m := range f.world.Google.All() {
			types[m.Type]++
		}
		if types["n4d-standard-4"] != 1 || types["n4d-standard-8"] != 1 || len(types) != 2 {
			t.Errorf("want one VM for each profile, got %v", types)
		}
	})
}

func TestPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.settings.Policy.MaxVMs = 1
		f.serve("example/api", 5, "fleet")
		f.start()
		f.queueIn("example/app", "fleet", 8, 10*time.Minute)
		time.Sleep(5 * time.Minute)
		f.queueIn("example/api", "fleet", 4, 10*time.Minute)
		jobs := f.check(12, 5*time.Hour)
		f.succeeded(jobs)
		app, api := waits(jobs, "example/app"), waits(jobs, "example/api")
		// The two that ran already go on. Then come all four of the more important repository.
		if api[3] > 20*time.Minute || app[2] < 30*time.Minute {
			t.Errorf("example/api waited %v, example/app %v", api, app)
		}
	})
}

func TestProfilesTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.settings.Policy.MaxVMs = 1
		f.serve("example/api", 0, "release")
		f.start()
		f.queueIn("example/app", "fleet", 24, 10*time.Minute) // two hours
		f.queueIn("example/api", "release", 2, 10*time.Minute)
		jobs := f.check(26, 6*time.Hour)
		f.succeeded(jobs)
		if api := waits(jobs, "example/api"); api[0] > time.Hour {
			t.Errorf("example/api waited %v for the only VM", api)
		}
		if n := len(f.world.Google.All()); n > 6 {
			t.Errorf("%d VMs, so the profiles took it away from each other too often", n)
		}
	})
}

// A runner whose job was cancelled must not keep its slot from another repository.
func TestRunnerIsTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.settings.Policy.MaxVMs = 1
		f.profile("fleet", func(p *policy.Profile) { p.IdleTimeout = 2 * time.Hour })
		f.serve("example/api", 0, "fleet")
		f.start()
		f.queueIn("example/app", "fleet", 1, 2*time.Minute)
		time.Sleep(6 * time.Minute) // the VM is warm
		cancelled := f.queueIn("example/app", "fleet", 2, time.Minute)
		time.Sleep(2 * time.Second)
		for _, j := range cancelled {
			f.world.GitHub.Cancel(j)
		}
		time.Sleep(time.Minute)
		if s := f.status(); len(s.VMs) != 1 || len(s.VMs[0].Runners) != 2 {
			t.Fatalf("want two runners that nobody needs: %+v", s.VMs)
		}
		f.queueIn("example/api", "fleet", 2, time.Minute)
		time.Sleep(5 * time.Minute)
		for _, j := range f.world.GitHub.Jobs() {
			if j.Repo == "example/api" && j.Result != "succeeded" {
				t.Errorf("%s is %s", j.Name, j.Status)
			}
		}
	})
}

// The other repositories go on, whatever is wrong with one.
func TestOneRepositoryDoesNotWork(t *testing.T) {
	for _, name := range []string{"example/unknown", "example/api"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				app := f.settings.Repositories[0]
				f.settings.Repositories = nil
				f.serve(name, 0, "fleet") // the first one, which the others wait for
				f.settings.Repositories = append(f.settings.Repositories, app)
				f.world.GitHub.SetPublic("example/api", true)
				f.start()
				f.queueIn("example/app", "fleet", 1, time.Minute)
				f.queueIn(name, "fleet", 1, time.Minute)
				time.Sleep(20 * time.Minute)
				for _, j := range f.world.GitHub.Jobs() {
					if (j.Result == "succeeded") != (j.Repo == "example/app") {
						t.Errorf("a job of %s is %s", j.Repo, j.Status)
					}
				}
				if name != "example/api" {
					return
				}
				synctest.Wait()
				f.world.GitHub.SetPublic("example/api", false)
				f.succeeded(f.check(2, 3*time.Hour))
			})
		})
	}
}

// Two controllers that start at the same moment must not divide the scale sets between them.
func TestTwoControllersAtOnce(t *testing.T) {
	for seed := range 10 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, func(r *http.Request) pretend.Trouble {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/runnerscalesets") {
						time.Sleep(50 * time.Millisecond) // so both want to create them
					}
					return pretend.None
				})
				f.settings.Policy.MaxVMs = 2
				f.serve("example/api", 0, "fleet", "release")
				f.serve("example/web", 0, "fleet")
				f.start()
				time.Sleep(time.Duration(seed) * 100 * time.Millisecond)
				f.start()
				time.Sleep(3 * time.Minute)
				f.queueIn("example/app", "fleet", 2, 20*time.Minute)
				f.queueIn("example/api", "fleet", 1, 20*time.Minute)
				f.queueIn("example/web", "fleet", 1, 20*time.Minute)
				jobs := f.check(4, 2*time.Hour)
				f.succeeded(jobs)
				if n := len(f.world.Google.All()); n != 2 {
					t.Errorf("%d VMs, want 2", n)
				}
				for _, j := range jobs {
					if w := j.Started.Sub(j.Queued); w > 3*time.Minute {
						t.Errorf("%s waited %s", j.Name, w)
					}
				}
			})
		})
	}
}

// The controller before was killed, so GitHub keeps some of its sessions for a while. Sessions that the new one gives up while GitHub still opens
// them must not stay either: they would be in the way of its next attempt, and so on without an end.
func TestTakeOverFromAKilledController(t *testing.T) {
	for seed := range 5 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var killed atomic.Bool
				var slow atomic.Int64
				f := newFleet(t, func(r *http.Request) pretend.Trouble {
					switch {
					case !strings.Contains(r.URL.Path, "/sessions"):
					case r.Method == http.MethodPost:
						time.Sleep(time.Duration(slow.Add(1)*37%10) * 50 * time.Millisecond)
					case killed.Load() && strings.Contains(r.URL.Path, "/example/web/"):
						return pretend.Refused
					}
					return pretend.None
				})
				f.serve("example/api", 0, "fleet", "release")
				f.serve("example/web", 0, "fleet", "release")
				stop := f.start()
				time.Sleep(time.Minute + time.Duration(seed)*time.Second)
				killed.Store(true)
				_ = stop()
				killed.Store(false)
				f.start()
				time.Sleep(30 * time.Second)
				if s := f.status(); s.Active || !strings.HasPrefix(s.WaitsFor, "example/web (") {
					t.Errorf("after 30 seconds: active %v, waits for %q", s.Active, s.WaitsFor)
				}
				time.Sleep(150 * time.Second) // GitHub keeps the sessions for 2 minutes
				if s := f.status(); !s.Active || s.WaitsFor != "" {
					t.Errorf("after 3 minutes: active %v, waits for %q", s.Active, s.WaitsFor)
				}
				f.queueIn("example/web", "release", 1, time.Minute)
				f.succeeded(f.check(1, 30*time.Minute))
			})
		})
	}
}

// Somebody else who keeps one of the scale sets is another controller, so this one must end.
func TestSessionIsTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.serve("example/api", 0, "fleet")
		f.start()
		time.Sleep(time.Minute)
		repo, err := f.settings.Repositories[1].Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		set, err := repo.ScaleSet(t.Context(), "fleet")
		if err != nil {
			t.Fatal(err)
		}
		f.world.GitHub.EndSessions("example/api")
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Minute)
		defer stop()
		_ = set.Listen(ctx, func(github.Update) {})
		f.mu.Lock()
		if len(f.ends) == 0 || !errors.Is(f.ends[0], github.ErrTaken) {
			t.Errorf("the first controller did not notice the other one: %v", f.ends)
		}
		f.mu.Unlock()
		f.queueIn("example/api", "fleet", 1, time.Minute)
		f.succeeded(f.check(1, time.Hour))
	})
}

// The first version did not write whose jobs a runner takes.
func TestUpdateFromTheFirstVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		stop := f.start()
		f.queueIn("example/app", "fleet", 1, 20*time.Minute)
		time.Sleep(5 * time.Minute)
		_ = stop()
		vms, err := f.provider().List(t.Context())
		if err != nil || len(vms) != 1 || len(vms[0].Orders.Runners) != 1 {
			t.Fatalf("want one VM with one runner: %+v, %v", vms, err)
		}
		vms[0].Orders.Runners[0].Repository = ""
		if err := f.provider().Send(t.Context(), vms[0].Ref, vms[0].Orders); err != nil {
			t.Fatal(err)
		}
		f.serve("example/api", 0, "fleet")
		f.start()
		time.Sleep(2 * time.Minute)
		if q := f.status().Queues[0]; q.Repository != "example/app" || q.Running != 1 {
			t.Errorf("after the update: %+v", q)
		}
		f.succeeded(f.check(1, time.Hour))
	})
}
