package history

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/michalwy/runner-fleet/internal/status"
)

// recallPause is how long Recall waits after a failure.
const recallPause = 10 * time.Second

// Recall gives a new controller what the store knows about the last 24 hours, once. While the store does not answer it asks again, and nobody
// waits for it. What the store lacks comes from GitHub, the clouds and Prometheus, as without a store.
func Recall(ctx context.Context, store Store, add func(status.Past), log *slog.Logger) {
	for fails := false; ; {
		call, cancel := context.WithTimeout(ctx, saveTime)
		past, err := store.Day(call, time.Now())
		cancel()
		if err == nil {
			add(past)
			log.Info("jobs and VMs before this start read from the history", "jobs", len(past.Jobs))
			return
		}
		if ctx.Err() != nil {
			return
		}
		if !fails {
			log.Warn("the history before this start cannot be read; everything else goes on", "error", err)
		}
		fails = true
		select {
		case <-ctx.Done():
			return
		case <-time.After(recallPause):
		}
	}
}

// Day is part of Store.
func (p *Postgres) Day(ctx context.Context, now time.Time) (past status.Past, err error) {
	args := pgx.NamedArgs{"fleet": p.fleet, "from": now.Add(-status.Remembered), "before": now.Add(-2 * status.Remembered)}
	var vms []VM
	var begins *time.Time
	err = pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := &reader{tx: tx}
		r.tables(ctx)
		r.all(ctx, `SELECT j.repository, coalesce(j.workflow, ''), j.name, j.runner, j.url, j.result, j.ended, coalesce(j.waited, 0), coalesce(j.ran, 0), j.lost, j.repeated, j.given_up,
    j.profile, coalesce(v.cloud, j.cloud, ''), /* trigger */, /* usage */
FROM jobs j LEFT JOIN vms v ON v.fleet = j.fleet AND v.name = j.vm WHERE j.fleet = @fleet AND j.ended >= @from`, args, func(scan func(...any) error) error {
			var j status.Job
			var waited, ran float64
			err := scan(append([]any{&j.Repository, &j.Workflow, &j.Name, &j.Runner, &j.URL, &j.Result, &j.Ended, &waited, &ran, &j.Lost, &j.Repeated, &j.GivenUp, &j.Profile, &j.Cloud,
				&j.Trigger.Event, &j.Trigger.Branch, &j.Trigger.PR}, usageFields(&j.Usage)...)...)
			j.Waited, j.Ran = seconds(waited), seconds(ran)
			past.Jobs = append(past.Jobs, j)
			return err
		})
		r.all(ctx, `SELECT name, profile, coalesce(variant, ''), slots, coalesce(price, 0), created, seen FROM vms WHERE fleet = @fleet AND seen >= @before`, args, func(scan func(...any) error) error {
			var v VM
			err := scan(&v.Name, &v.Profile, &v.Variant, &v.Slots, &v.Price, &v.Created, &v.Seen)
			vms = append(vms, v)
			return err
		})
		r.all(ctx, `SELECT min(created) FROM vms WHERE fleet = @fleet`, args, func(scan func(...any) error) error { return scan(&begins) })
		if r.prices {
			r.all(ctx, `SELECT cloud, type, zone, at, price FROM spot_prices WHERE fleet = @fleet ORDER BY at`, args, func(scan func(...any) error) error {
				m, c := status.Machine{Spot: true}, status.PriceChange{}
				err := scan(&m.Cloud, &m.Type, &m.Zone, &c.At, &c.USD)
				if past.Lines == nil {
					past.Lines = map[status.Machine][]status.PriceChange{}
				}
				past.Lines[m] = append(past.Lines[m], c)
				return err
			})
		}
		return r.err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return status.Past{}, nil // no table: nothing was ever saved
	}
	if err != nil || begins == nil {
		return past, err
	}
	for _, v := range vms {
		if v.Price > 0 && now.Sub(v.Seen) < status.Remembered {
			past.Prices = append(past.Prices, status.VMPrice{VM: v.Name, USD: v.Price, Slots: v.Slots})
		}
	}
	past.Points, past.Shares = lived(now, *begins, past.Jobs, vms)
	return past, nil
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// stay is a time in which something was there.
type stay struct{ from, until time.Time }

// within returns how much of it is in another one.
func (s stay) within(o stay) time.Duration {
	from, until := s.from, s.until
	if from.Before(o.from) {
		from = o.from
	}
	if until.After(o.until) {
		until = o.until
	}
	return max(0, until.Sub(from))
}

// lived works out what the charts show from when jobs and VMs were there. It says nothing about the time before the first VM of the store and after
// the last thing in it.
func lived(now, begins time.Time, jobs []status.Job, vms []VM) (points []status.Point, shares []status.Share) {
	var last time.Time
	var there, waiting, running []stay
	for _, v := range vms {
		there = append(there, stay{v.Created, v.Seen})
		last = latest(last, v.Seen)
	}
	for _, j := range jobs {
		began := j.Ended.Add(-j.Ran)
		running, waiting = append(running, stay{began, j.Ended}), append(waiting, stay{began.Add(-j.Waited), began})
		last = latest(last, j.Ended)
	}
	first := latest(now.Add(-status.Remembered), begins).UTC().Truncate(status.Step)
	steps := max(0, int(last.Sub(first)/status.Step)) // without the one that the store knows only a part of
	v, w, r := peaks(there, first, steps), peaks(waiting, first, steps), peaks(running, first, steps)
	for i := range steps {
		step := stay{first.Add(time.Duration(i) * status.Step), first.Add(time.Duration(i+1) * status.Step)}
		day := stay{step.until.Add(-status.Remembered), step.until}
		p := status.Point{Start: step.from, VMs: v[i], Waiting: w[i], Running: r[i]}
		of := map[[2]string]float64{}
		for k, s := range there {
			p.VMHours += s.within(day).Hours()
			if part := s.within(step); part > 0 {
				of[[2]string{vms[k].Profile, vms[k].Variant}] += part.Seconds() / status.Step.Seconds()
			}
		}
		points = append(points, p)
		for name, n := range of {
			shares = append(shares, status.Share{Start: step.from, Profile: name[0], Variant: name[1], VMs: math.Round(n*1000) / 1000})
		}
	}
	return points, shares
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// peaks returns how many were there at once at most in each step.
func peaks(all []stay, first time.Time, steps int) []int {
	type change struct {
		at time.Time
		by int
	}
	var changes []change
	for _, s := range all {
		if s.until.After(s.from) {
			changes = append(changes, change{s.from, 1}, change{s.until, -1})
		}
	}
	slices.SortFunc(changes, func(a, b change) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.by, b.by)) }) // the end of one comes before the begin of the next
	most := make([]int, steps)
	n, next := 0, 0
	for i := range most {
		begin := first.Add(time.Duration(i) * status.Step)
		for ; next < len(changes) && !changes[next].at.After(begin); next++ {
			n += changes[next].by
		}
		most[i] = n
		for ; next < len(changes) && changes[next].at.Before(begin.Add(status.Step)); next++ {
			n += changes[next].by
			most[i] = max(most[i], n)
		}
	}
	return most
}
