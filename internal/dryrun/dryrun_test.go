package dryrun_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/dryrun"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
)

// jobs are those that GitHub knows, run by somebody else.
type jobs struct {
	mu    sync.Mutex
	jobs  []github.Live
	last  int64
	asked int
}

func (r *jobs) queue(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for range n {
		r.last++
		r.jobs = append(r.jobs, github.Live{ID: r.last, Job: github.Job{Name: fmt.Sprint("job-", r.last), Run: 1}, Labels: []string{"ubuntu-24.04"}, Queued: time.Now()})
	}
}

func (r *jobs) end(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs = r.jobs[n:]
}

func (r *jobs) Live(context.Context) ([]github.Live, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked++
	return slices.Clone(r.jobs), nil
}

func (r *jobs) IsPrivate(context.Context) (bool, error) { return true, nil }

func TestDryRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		all, world := &jobs{}, dryrun.New()
		profile := policy.Profile{Slots: 2, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour}
		own := controller.Profile{"": {Limits: cloud.JobLimits{Memory: 6 << 30}, Candidates: []controller.Candidate{{Tier: 1, Machine: cloud.Machine{Cloud: "google", Type: "e2-standard-4", Zone: "europe-west1-b"}}}}}
		c := controller.New(controller.Settings{
			Fleet:    "example",
			Policy:   policy.Settings{MaxVMs: 2, MaxVMHours: 100, Profiles: map[string]policy.Profile{"fleet": profile, "release": profile}},
			Profiles: map[string]controller.Profile{"fleet": own, "release": own},
			Repositories: []controller.Repository{{
				Name: "example/app", Profiles: []string{"fleet", "release"},
				Open: func(context.Context) (controller.Source, error) {
					return world.Source(all, map[string]string{"fleet": "ubuntu-24.04"}), nil
				},
			}},
		}, map[string]cloud.Provider{"google": world.Cloud("google"), "aws": world.Cloud("aws")}, slog.New(slog.DiscardHandler))
		done := make(chan error, 1)
		go func() { done <- c.Run(ctx) }()

		want := func(vms, waiting, running int) {
			t.Helper()
			synctest.Wait()
			s := c.Status()
			if q := s.Queues[0]; len(s.VMs) != vms || q.Waiting != waiting || q.Running != running {
				t.Errorf("%d VMs, %d jobs wait, %d run; want %d, %d and %d", len(s.VMs), q.Waiting, q.Running, vms, waiting, running)
			}
		}
		all.queue(6)
		time.Sleep(3 * time.Minute)
		want(2, 0, 4) // the limit is a brake: GitHub would keep the other two
		if s := c.Status(); s.Queues[0].Held != 2 || len(s.Current) != 6 || s.Current[0].Name != "job-5" && s.Current[0].Name != "job-6" || s.Current[5].Runner == "" {
			t.Errorf("held back: %d, %+v", s.Queues[0].Held, s.Current)
		}
		all.end(3)
		time.Sleep(3 * time.Minute)
		want(2, 0, 3)
		all.end(3)
		time.Sleep(20 * time.Minute)
		want(0, 0, 0)
		if finished := c.Status().Queues[0].Totals.Finished["ended"]; finished != 6 {
			t.Errorf("%d jobs ended, want 6", finished)
		}
		if q := c.Status().Queues[1]; q.Waiting+q.Running+len(q.Totals.Finished) > 0 {
			t.Errorf("jobs with another label count: %+v", q)
		}
		if all.asked > 53 {
			t.Errorf("GitHub was asked %d times in 26 minutes, for each queue", all.asked)
		}
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}
