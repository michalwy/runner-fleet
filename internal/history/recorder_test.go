package history_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// memory is a store that can fail.
type memory struct {
	history.Store
	sync.Mutex
	down     bool
	jobs     map[string]status.Job
	vms      map[string]history.VM
	writes   int
	migrated int
	settled  int
	before   time.Time

	gone      []string
	prices    []string
	answers   []status.Answer
	elsewhere []status.Job
	read      map[string]time.Time
}

func (m *memory) Migrate(context.Context) error {
	m.Lock()
	defer m.Unlock()
	if m.down {
		return errors.New("down")
	}
	m.migrated++
	return nil
}

func (m *memory) Save(_ context.Context, jobs []status.Job, vms []history.VM) error {
	m.Lock()
	defer m.Unlock()
	if m.down {
		return errors.New("down")
	}
	for _, j := range jobs {
		m.jobs[j.Runner] = j
		m.writes++
	}
	for _, v := range vms {
		m.vms[v.Name] = v
	}
	return nil
}

func (m *memory) SaveGone(_ context.Context, taken map[string]time.Time, refused []status.Refused) error {
	m.Lock()
	defer m.Unlock()
	for name := range taken {
		m.gone = append(m.gone, name)
	}
	for _, v := range refused {
		m.gone = append(m.gone, v.VM)
	}
	return nil
}

func (m *memory) SavePrices(_ context.Context, lines map[status.Machine][]status.PriceChange) error {
	m.Lock()
	defer m.Unlock()
	for k, line := range lines {
		for _, c := range line {
			m.prices = append(m.prices, fmt.Sprintf("%s %g", k.Cloud, c.USD))
		}
	}
	return nil
}

func (m *memory) SaveAnswers(_ context.Context, answers []status.Answer) error {
	m.Lock()
	defer m.Unlock()
	m.answers = append(m.answers, answers...)
	return nil
}

func (m *memory) SaveElsewhere(_ context.Context, jobs []status.Job, read map[string]time.Time, _ map[string]bool) error {
	m.Lock()
	defer m.Unlock()
	m.elsewhere, m.read = append(m.elsewhere, jobs...), read
	return nil
}

func (m *memory) Settle(_ context.Context, unknown string, find history.Finder) error {
	m.Lock()
	defer m.Unlock()
	m.settled++
	for i, j := range m.elsewhere {
		if place, _ := find(j.Machine, j.Runner); j.Place == unknown && place != "" {
			m.elsewhere[i].Place = place
		}
	}
	return nil
}

func (m *memory) Forget(_ context.Context, before time.Time) error {
	m.Lock()
	defer m.Unlock()
	m.before = before
	return nil
}

func TestRecorder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{jobs: map[string]status.Job{}, vms: map[string]history.VM{}, down: true}
		var log strings.Builder
		f := status.Fleet{Active: true, VMs: []status.VM{{Name: "short"}}, Ended: []status.Job{{Runner: "a"}}}
		r := history.Recorder{
			Store: store, Keep: 90 * 24 * time.Hour, Log: slog.New(slog.NewTextHandler(&log, nil)),
			Fleet: func() status.Fleet { store.Lock(); defer store.Unlock(); f.Now = time.Now(); return f },
		}
		pass := func(d time.Duration) { store.Unlock(); time.Sleep(d); synctest.Wait(); store.Lock() }
		store.Lock()
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		pass(time.Minute)
		f.VMs, f.Ended = nil, append(f.Ended, status.Job{Runner: "b"})
		pass(3 * time.Hour)
		if n := strings.Count(log.String(), "cannot be written"); n != 1 {
			t.Errorf("%d lines about it:\n%s", n, log.String())
		}
		store.down = false
		pass(time.Minute)
		if len(store.jobs) != 2 || len(store.vms) != 1 || !strings.Contains(log.String(), "written again") {
			t.Errorf("not everything was added later: %+v", store)
		}
		if store.migrated != 1 {
			t.Errorf("%d migrations, want one that succeeds", store.migrated)
		}
		if d := time.Since(store.before); d < 90*24*time.Hour || d > 90*24*time.Hour+2*time.Minute {
			t.Errorf("forgets what is older than %s", d)
		}
		f.Ended = []status.Job{{Runner: "a"}, {Runner: "b", Workflow: "CI"}}
		pass(time.Hour)
		if store.writes != 3 || store.jobs["b"].Workflow != "CI" {
			t.Errorf("%d writes, want one more for the change: %+v", store.writes, store.jobs)
		}
		f.Elsewhere = &status.Elsewhere{Ended: []status.Job{{ID: 1}, {ID: 2}}, Read: map[string]time.Time{"example/app": time.Now()}}
		pass(time.Hour)
		if len(store.elsewhere) != 2 || len(store.read) != 1 || store.writes != 3 {
			t.Errorf("each job elsewhere is saved once, and not among those of the fleet: %+v", store)
		}
		f.VMs = []status.VM{{Name: "asked", Asked: true}}
		f.Taken, f.Refused = map[string]time.Time{"short": time.Now()}, []status.Refused{{VM: "none"}}
		pass(time.Hour)
		if strings.Join(store.gone, " ") != "short none" || len(store.vms) != 1 {
			t.Errorf("what became of a VM is saved once, and none that perhaps never exists: %+v", store)
		}
		slow, told := status.Machine{Cloud: "verda"}, status.Machine{Cloud: "aws"}
		line := []status.PriceChange{{At: time.Now(), USD: 0.1}}
		f.Prices = map[status.Machine]status.PriceLine{slow: {Changes: line, Own: true}, told: {Changes: line}}
		pass(time.Hour)
		f.Prices = map[status.Machine]status.PriceLine{slow: {Changes: append(line, status.PriceChange{At: time.Now(), USD: 0.2}), Own: true}}
		pass(time.Hour)
		if got := strings.Join(store.prices, ", "); got != "verda 0.1, verda 0.2" {
			t.Errorf("each price is saved once, and none that the cloud tells again: %s", got)
		}
		f.Active, f.Ended = false, append(f.Ended, status.Job{Runner: "c"})
		pass(time.Hour)
		if store.writes != 3 {
			t.Error("a controller that does not lead writes")
		}
		store.Unlock()
		stop()
		<-done
	})
}

// The places of the configuration are given to earlier jobs once after the start, and again only if it failed.
func TestRecorderSettles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{jobs: map[string]status.Job{}, vms: map[string]history.VM{}, down: true, elsewhere: []status.Job{{ID: 1, Place: "Other", Runner: "bench-1"}, {ID: 2, Place: "Other", Runner: "x"}}}
		r := history.Recorder{
			Store: store, Fleet: func() status.Fleet { return status.Fleet{Active: true, Now: time.Now()} }, Keep: 48 * time.Hour, Log: slog.New(slog.DiscardHandler),
			Unknown: "Other", Find: func(_, runner string) (string, *float64) {
				return map[string]string{"bench-1": "Workshop"}[runner], nil
			},
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		time.Sleep(time.Minute)
		store.Lock()
		if store.settled != 0 {
			t.Error("the store is down")
		}
		store.down = false
		store.Unlock()
		time.Sleep(5 * time.Minute)
		cancel()
		<-done
		if store.settled != 1 || store.elsewhere[0].Place != "Workshop" || store.elsewhere[1].Place != "Other" {
			t.Errorf("%d times: %+v", store.settled, store.elsewhere)
		}
	})
}
