package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/actions/scaleset"
)

const (
	setPrefix   = "trial-"
	runnerGroup = 1 // the default group, the only one that a repository of a personal account has
)

// set is one scale set with its message session. Every trial has its own, so that they can run side by side.
type set struct {
	t    *trial
	name string
	id   int

	mu       sync.Mutex
	capacity int
	wakePoll context.CancelFunc
	stats    scaleset.RunnerScaleSetStatistic
	seen     []message
	changed  chan struct{} // closed and replaced on every message
	err      error         // why listening ended
	runners  map[string]bool
	lastID   int64 // of the newest runner
	stop     context.CancelFunc
	done     chan struct{}
}

type message struct {
	at     time.Time
	kind   scaleset.MessageType
	job    string
	result string
	runner string
}

func (t *trial) newSet(ctx context.Context, name string, capacity int) (*set, error) {
	created, err := t.sets.CreateRunnerScaleSet(ctx, &scaleset.RunnerScaleSet{
		Name:          setPrefix + name,
		RunnerGroupID: runnerGroup,
		RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
	})
	if err != nil {
		return nil, fmt.Errorf("create scale set %s: %w", name, err)
	}
	session, err := t.sets.MessageSessionClient(ctx, created.ID, "runner-fleet-trial")
	if err != nil {
		return nil, fmt.Errorf("session of %s: %w", name, err)
	}
	listening, stop := context.WithCancel(ctx)
	s := &set{
		t: t, name: setPrefix + name, id: created.ID, capacity: capacity,
		changed: make(chan struct{}), runners: map[string]bool{}, stop: stop, done: make(chan struct{}),
	}
	if first := session.Session().Statistics; first != nil {
		s.stats = *first
	}
	t.rec.event("scale-set", fields{"set": s.name, "capacity": capacity})
	go s.listen(listening, session)
	return s, nil
}

func (s *set) listen(ctx context.Context, session *scaleset.MessageSessionClient) {
	defer close(s.done)
	last := 0
	for ctx.Err() == nil {
		s.mu.Lock()
		capacity := s.capacity
		poll, cancel := context.WithCancel(ctx)
		s.wakePoll = cancel
		s.mu.Unlock()

		m, err := session.GetMessage(poll, last, capacity)
		interrupted := poll.Err() != nil
		cancel()
		switch {
		case err != nil && interrupted:
			continue // the capacity changed, or the trial ended
		case err == nil && m == nil:
			continue
		case err == nil:
			last = m.MessageID
			err = s.handle(ctx, session, m)
		}
		if err != nil {
			s.t.rec.event("listening-failed", fields{"set": s.name, "error": err.Error()})
			s.mu.Lock()
			s.err = err
			close(s.changed)
			s.changed = make(chan struct{})
			s.mu.Unlock()
			break
		}
	}
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err := session.Close(closing); err != nil {
		s.t.rec.event("session-not-closed", fields{"set": s.name, "error": err.Error()})
	}
}

func (s *set) handle(ctx context.Context, session *scaleset.MessageSessionClient, m *scaleset.RunnerScaleSetMessage) error {
	now := time.Now()
	var news []message
	var offered []int64
	for _, j := range m.JobAvailableMessages {
		offered = append(offered, j.RunnerRequestID)
		news = append(news, message{at: now, kind: j.MessageType, job: j.JobDisplayName})
	}
	for _, j := range m.JobAssignedMessages {
		news = append(news, message{at: now, kind: j.MessageType, job: j.JobDisplayName})
	}
	for _, j := range m.JobStartedMessages {
		news = append(news, message{at: now, kind: j.MessageType, job: j.JobDisplayName, runner: j.RunnerName})
	}
	for _, j := range m.JobCompletedMessages {
		news = append(news, message{now, j.MessageType, j.JobDisplayName, j.Result, j.RunnerName})
	}
	for _, n := range news {
		s.t.rec.event("message", fields{"set": s.name, "kind": n.kind, "job": n.job, "result": n.result, "runner": n.runner})
	}
	if len(offered) > 0 {
		if _, err := session.AcquireJobs(ctx, offered); err != nil {
			return fmt.Errorf("acquire: %w", err)
		}
	}
	s.mu.Lock()
	if m.Statistics != nil {
		s.stats = *m.Statistics
	}
	s.seen = append(s.seen, news...)
	for _, n := range news {
		if n.kind == scaleset.MessageTypeJobCompleted {
			delete(s.runners, n.runner)
		}
	}
	st := s.stats
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	s.t.rec.event("statistics", fields{
		"set": s.name, "available": st.TotalAvailableJobs, "assigned": st.TotalAssignedJobs, "running": st.TotalRunningJobs,
		"registered": st.TotalRegisteredRunners, "idle": st.TotalIdleRunners,
	})
	return session.DeleteMessage(context.WithoutCancel(ctx), m.MessageID)
}

// setCapacity reports a new capacity at once, instead of after the current long poll.
func (s *set) setCapacity(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.capacity = n
	if s.wakePoll != nil {
		s.wakePoll()
	}
	s.t.rec.event("capacity", fields{"set": s.name, "capacity": n})
}

// wait blocks until the scale set is in the wanted state.
func (s *set) wait(ctx context.Context, ok func(st scaleset.RunnerScaleSetStatistic, seen []message) bool) error {
	for {
		s.mu.Lock()
		fits, err, changed := ok(s.stats, slices.Clone(s.seen)), s.err, s.changed
		s.mu.Unlock()
		if fits {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func assigned(st scaleset.RunnerScaleSetStatistic, _ []message) bool { return st.TotalAssignedJobs > 0 }

func (s *set) messages() []message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// startRunners orders n runners for this scale set and returns when the orders are written.
func (s *set) startRunners(ctx context.Context, n int) error {
	configs := map[string]string{}
	for range n {
		name := fmt.Sprintf("%s-%d", s.name, s.t.runnerNumber.Add(1))
		jit, err := s.t.sets.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: name}, s.id)
		if err != nil {
			return fmt.Errorf("runner configuration: %w", err)
		}
		configs[name] = jit.EncodedJITConfig
		if jit.Runner != nil {
			s.mu.Lock()
			s.lastID = int64(jit.Runner.ID)
			s.mu.Unlock()
		}
		s.t.rec.event("runner-ordered", fields{"runner": name, "configuration_bytes": len(jit.EncodedJITConfig)})
	}
	s.mu.Lock()
	for name := range configs {
		s.runners[name] = true
	}
	s.mu.Unlock()
	_, err := s.t.mail.send(ctx, func(o *orders) {
		for name, jit := range configs {
			o.Runners[name] = jit
		}
	})
	return err
}

// follow keeps as many runners as GitHub asks for, until ctx ends.
func (s *set) follow(ctx context.Context) error {
	for {
		s.mu.Lock()
		missing, err, changed := s.stats.TotalAssignedJobs-len(s.runners), s.err, s.changed
		s.mu.Unlock()
		if err != nil {
			return err
		}
		if missing > 0 {
			if err := s.startRunners(ctx, missing); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		}
	}
}

// forget takes a killed runner out of the count.
func (s *set) forget(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.runners, name)
}

// close ends the session and deletes the scale set.
func (s *set) close(ctx context.Context) error {
	s.stop()
	<-s.done
	return s.t.sets.DeleteRunnerScaleSet(ctx, s.id)
}

// removeSets deletes every scale set of the trial, also those of an earlier run, and checks that none is left.
func (t *trial) removeSets(ctx context.Context) error {
	sets, err := t.sets.ListRunnerScaleSets(ctx, runnerGroup)
	if err != nil {
		return fmt.Errorf("list scale sets: %w", err)
	}
	var errs []error
	for _, s := range sets {
		if strings.HasPrefix(s.Name, setPrefix) {
			errs = append(errs, wrap("delete "+s.Name, t.sets.DeleteRunnerScaleSet(ctx, s.ID)))
		}
	}
	return errors.Join(errs...)
}
