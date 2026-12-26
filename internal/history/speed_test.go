package history_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

func TestSpeed(t *testing.T) {
	p := open(t, "example", database(t))
	migrate(t, p)
	var vms []history.VM
	var jobs []status.Job
	for day := range 35 { // the last week of them is too long ago
		for i, kind := range []string{"slow-8", "fast-8"} {
			if i == 1 && day >= 12 {
				continue
			}
			name := fmt.Sprintf("example-%d-%d", day, i)
			at := now.Add(-time.Duration(day)*24*time.Hour - 3*time.Hour)
			vms = append(vms, history.VM{Name: name, Profile: "fleet", Machine: machine("google", kind), Slots: 2, JobTime: []float64{1.2, 1}[i], Created: at, Seen: at.Add(2 * time.Hour)})
			add := func(job string, ran time.Duration) {
				jobs = append(jobs, status.Job{Name: job, Workflow: "CI", Repository: "example/app", Runner: name + "-" + job, Result: "succeeded", Ended: at.Add(ran), Ran: ran})
			}
			add("test", time.Duration(60-15*i)*time.Minute) // the fast one needs three quarters
			add("lint", time.Duration(30-15*i)*time.Minute) // or a half
			if day < 5 {
				add("rare", time.Minute)
			}
		}
	}
	if err := p.Save(t.Context(), jobs, vms); err != nil {
		t.Fatal(err)
	}
	s, err := p.Speed(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Jobs) != 4 || s.Jobs[0].Name != "lint" || s.Jobs[0].Machine != "slow-8" || s.Jobs[0].Runs != 28 || s.Jobs[0].Ran != 1800 || s.Jobs[3].Runs != 12 {
		t.Errorf("%+v", s.Jobs)
	}
	if len(s.Machines) != 2 || s.Machines[0].Machine != "fast-8" || s.Machines[0].Runs != 24 || s.Machines[1].Runs != 56 {
		t.Fatalf("%+v", s.Machines)
	}
	fast, slow := s.Machines[0], s.Machines[1]
	near(t, "configured", fast.JobTime, 1)
	near(t, "slow", slow.Measured, 1.2)
	near(t, "fast", fast.Measured*fast.Measured, 1.2*1.2*0.75*0.5)
	// In 28 days 60 and 30 minutes together, and 5 times a third one of a minute.
	near(t, "busy", slow.Busy, (28*(60+30+30+30)+5*(2+2+1))/2.0/(28*90+5))
}

type speedometer struct {
	fails atomic.Bool
	asked atomic.Int32
}

func (s *speedometer) Speed(_ context.Context, at time.Time) (*history.Speed, error) {
	s.asked.Add(1)
	if s.fails.Load() {
		return nil, errors.New("down")
	}
	return &history.Speed{At: at}, nil
}

func TestMeter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store speedometer
		var leads atomic.Bool
		var log strings.Builder
		m := history.Meter{Store: &store, Leads: leads.Load, Log: slog.New(slog.NewTextHandler(&log, nil))}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { m.Run(ctx); close(done) }()
		pass := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
		pass(time.Hour)
		if store.asked.Load() != 0 || m.Speed() != nil {
			t.Error("a controller that does not lead measures")
		}
		leads.Store(true)
		pass(150 * time.Minute)
		if n := store.asked.Load(); n != 3 || m.Speed() == nil {
			t.Errorf("asked %d times in two and a half hours", n)
		}
		store.fails.Store(true)
		pass(time.Hour)
		if n := strings.Count(log.String(), "cannot be measured"); n != 1 || m.Speed() == nil {
			t.Errorf("%d lines about it, last result: %v", n, m.Speed())
		}
		leads.Store(false)
		pass(time.Minute)
		if m.Speed() != nil {
			t.Error("a controller that leads no more has a result")
		}
		stop()
		<-done
	})
}
