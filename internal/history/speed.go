package history

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Speed is how fast jobs have been on each kind of machine, for monitoring.
type Speed struct {
	At       time.Time
	Jobs     []JobSpeed
	Machines []MachineSpeed
	Usage    []JobUsage
}

// JobSpeed is about a job on a kind of machine.
type JobSpeed struct {
	JobID
	Cloud, Machine string
	Ran            float64 // seconds, the middle value of the runs that succeeded
	Runs           int
}

// MachineSpeed is about all jobs on a kind of machine. What is not known is 0.
type MachineSpeed struct {
	Cloud, Machine string
	JobTime        float64 // as the configuration had it
	Measured       float64 // as Group.Measured
	Runs           int     // on which Measured rests
	Busy           float64 // the part of the slots that had a job while jobs ran, from 0 to 1
}

// Limits of Speed. They keep the number of series small.
const (
	speedTime = 28 * 24 * time.Hour // whole weeks, so that each day of the week counts the same
	speedRuns = 10
	speedJobs = 200
)

// Speed calculates it for the time before now.
func (p *Postgres) Speed(ctx context.Context, now time.Time) (*Speed, error) {
	args := p.args(Query{From: now.Add(-speedTime), To: now})
	found := &Speed{At: now}
	err := pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := &reader{tx: tx}
		places := middles(ctx, r, args)
		index := map[[2]string]int{}
		var machines []Group
		for at, n := range places {
			if at.Machine == "" {
				continue
			}
			key := [2]string{at.Cloud, at.Machine}
			i, ok := index[key]
			if !ok {
				i = len(machines)
				index[key], machines = i, append(machines, Group{Cloud: at.Cloud, Machine: at.Machine})
			}
			machines[i].Jobs += n.jobs
			if n.jobs >= speedRuns {
				found.Jobs = append(found.Jobs, JobSpeed{at.JobID, at.Cloud, at.Machine, n.ran, n.jobs})
			}
		}
		configured(ctx, r, args, machines)
		runs := measure(machines, places, speedRuns)
		for i, g := range machines {
			found.Machines = append(found.Machines, MachineSpeed{Cloud: g.Cloud, Machine: g.Machine, JobTime: g.JobTime, Measured: g.Measured, Runs: runs[i]})
		}
		// Each job counts for as long as it ran. The jobs beside it are those of the same VM, and there are few of them.
		r.all(ctx, `WITH ran AS (
    SELECT vm, runner, ended, ended - ran * interval '1 second' AS started, ran FROM jobs WHERE fleet = @fleet AND ended >= @from AND ended < @to AND ran > 0
)
SELECT v.cloud, v.type, (sum(extract(epoch FROM least(a.ended, b.ended) - greatest(a.started, b.started)) / v.slots) / sum(CASE WHEN a.runner = b.runner THEN a.ran END))::double precision
FROM ran a JOIN ran b ON b.vm = a.vm AND b.started < a.ended AND b.ended > a.started JOIN vms v ON v.fleet = @fleet AND v.name = a.vm
GROUP BY 1, 2`, args, func(scan func(...any) error) error {
			var in, machine string
			var busy float64
			err := scan(&in, &machine, &busy)
			for i := range found.Machines {
				if m := &found.Machines[i]; m.Cloud == in && m.Machine == machine {
					m.Busy = min(1, busy)
				}
			}
			return err
		})
		r.tables(ctx) // only now: with it the questions above would be about the jobs elsewhere too
		args["least"], args["most"] = speedRuns, speedJobs
		found.Usage = usage(ctx, r, args)
		return r.err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(found.Machines, func(a, b MachineSpeed) int {
		return cmp.Or(cmp.Compare(a.Cloud, b.Cloud), cmp.Compare(a.Machine, b.Machine))
	})
	slices.SortFunc(found.Jobs, func(a, b JobSpeed) int {
		return cmp.Or(cmp.Compare(b.Runs, a.Runs), cmp.Compare(a.Repository, b.Repository), cmp.Compare(a.Workflow, b.Workflow), cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Cloud, b.Cloud), cmp.Compare(a.Machine, b.Machine))
	})
	found.Jobs = found.Jobs[:min(len(found.Jobs), speedJobs)]
	return found, nil
}

// How often a Meter calculates.
const (
	measureEvery = time.Hour
	measureAgain = 5 * time.Minute // after a failure
	measureTime  = time.Minute     // the longest that it may take
)

// Meter calculates the speed now and then, so that nobody who reads the metrics waits for the database.
type Meter struct {
	Store interface {
		Speed(ctx context.Context, now time.Time) (*Speed, error)
	}
	Leads func() bool // only the controller that leads measures
	Log   *slog.Logger

	last atomic.Pointer[Speed]
}

// Speed returns the last result, or nil.
func (m *Meter) Speed() *Speed { return m.last.Load() }

// Run measures until the context ends.
func (m *Meter) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute) // the first time after a minute, when the tables are there
	defer tick.Stop()
	var next time.Time
	fails := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now := time.Now()
		if !m.Leads() {
			m.last.Store(nil)
			next = time.Time{}
			continue
		}
		if now.Before(next) {
			continue
		}
		within, cancel := context.WithTimeout(ctx, measureTime)
		found, err := m.Store.Speed(within, now)
		cancel()
		if err != nil {
			next = now.Add(measureAgain)
			if !fails && ctx.Err() == nil {
				m.Log.Warn("the speed of the machines cannot be measured; everything else goes on", "error", err)
			}
			fails = true
			continue
		}
		m.last.Store(found)
		next, fails = now.Add(measureEvery), false
	}
}
