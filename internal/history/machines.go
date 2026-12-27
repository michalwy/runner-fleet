package history

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/michalwy/runner-fleet/internal/status"
)

// VMs is what became of the VMs of one kind in some time.
type VMs struct {
	Profile, Variant string
	status.Machine
	Created int
	Taken   int     // back by the cloud
	Refused int     // wanted, but the cloud had no capacity; they are not in Created
	Hours   float64 // in which they were there
	Jobs    int     // that ended
	Cost    float64 // USD of these hours
	Used    float64 // the part of it for jobs
	// Unpriced is how many of the VMs that were there have no known price. Cost lacks them.
	Unpriced int
}

// Each is what a job cost with the unused part of the VMs, or 0.
func (v VMs) Each() float64 { return v.Cost / float64(max(1, v.Jobs)) }

// Unused is the part of the cost that was not for jobs.
func (v VMs) Unused() float64 {
	if v.Cost == 0 {
		return 0
	}
	return max(0, v.Cost-v.Used) / v.Cost
}

// Add adds those of another kind.
func (v *VMs) Add(o VMs) {
	v.Created, v.Taken, v.Refused, v.Jobs, v.Unpriced = v.Created+o.Created, v.Taken+o.Taken, v.Refused+o.Refused, v.Jobs+o.Jobs, v.Unpriced+o.Unpriced
	v.Hours, v.Cost, v.Used = v.Hours+o.Hours, v.Cost+o.Cost, v.Used+o.Used
}

// goneStep is the step that brought what Taken and Refused need.
const goneStep = 5

// As everywhere, a job belongs to the time in which it ended.
const machines = `WITH work AS (
    SELECT vm, count(*) AS jobs, coalesce(sum(ran), 0) / 3600 AS hours FROM jobs WHERE fleet = @fleet AND ended >= @from AND ended < @to GROUP BY vm
), every AS (
    SELECT profile, coalesce(variant, '') AS variant, cloud, type, zone, spot, (created >= @from)::int AS created, (/* taken */)::int AS taken, 0 AS refused,
        extract(epoch FROM greatest(least(seen, @to) - greatest(created, @from), interval '0')) / 3600 AS hours, coalesce(jobs, 0) AS jobs, price, price * work.hours / slots AS used
    FROM vms LEFT JOIN work ON vm = name WHERE fleet = @fleet AND seen >= @from AND created < @to /* existed */
    /* refused */
)
SELECT profile, variant, cloud, type, zone, spot, sum(created), sum(taken), sum(refused), sum(hours)::double precision, sum(jobs)::bigint, coalesce(sum(price * hours), 0)::double precision,
    coalesce(sum(used), 0)::double precision, count(*) FILTER (WHERE price IS NULL AND refused = 0)
FROM every WHERE @cloud IN ('', cloud) AND @machine IN ('', type) GROUP BY 1, 2, 3, 4, 5, 6 ORDER BY 1, 2, 3, 4, 5, 6`

// existed leaves out what a list of the cloud had for a moment before it said that there is no capacity.
const existed = "AND NOT EXISTS (SELECT FROM refused WHERE refused.fleet = @fleet AND refused.vm = name)"

const refused = `UNION ALL SELECT profile, coalesce(variant, ''), cloud, type, zone, spot, 0, 0, 1, 0, 0, NULL, NULL FROM refused WHERE fleet = @fleet AND at >= @from AND at < @to`

// Machines is part of Store.
func (p *Postgres) Machines(ctx context.Context, from, to time.Time) (all []VMs, since time.Time, err error) {
	err = pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := &reader{tx: tx}
		r.tables(ctx)
		all, since = r.machines(ctx, p.args(Query{From: from, To: to}))
		return r.err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return nil, time.Time{}, nil // no table: nothing was ever saved
	}
	return all, since, err
}

// Spent is part of Store.
func (p *Postgres) Spent(ctx context.Context, from, to time.Time) (sum VMs, first time.Time, err error) {
	err = pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r, args := &reader{tx: tx}, p.args(Query{From: from, To: to})
		r.tables(ctx)
		all, _ := r.machines(ctx, args)
		for _, v := range all {
			sum.Add(v)
		}
		r.all(ctx, "SELECT created FROM vms WHERE fleet = @fleet ORDER BY created LIMIT 1", args, func(scan func(...any) error) error { return scan(&first) })
		return r.err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return VMs{}, time.Time{}, nil // no table: nothing was ever saved
	}
	return sum, first, err
}

// Hour is what the VMs cost in an hour.
type Hour struct {
	At   time.Time // when it began
	Cost float64   // USD
}

const hourly = `SELECT hour, sum(price * extract(epoch FROM least(seen, @to, hour + interval '1 hour') - greatest(created, @from, hour)) / 3600)::double precision
FROM vms, generate_series(date_trunc('hour', greatest(created, @from), 'UTC'), least(seen, @to), interval '1 hour') AS hour
WHERE fleet = @fleet AND seen >= @from AND created < @to AND price > 0 /* existed */ GROUP BY 1 ORDER BY 1`

// Hourly is part of Store.
func (p *Postgres) Hourly(ctx context.Context, from, to time.Time) (all []Hour, err error) {
	err = pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := &reader{tx: tx}
		r.tables(ctx)
		r.all(ctx, hourly, p.args(Query{From: from, To: to}), func(scan func(...any) error) error {
			var h Hour
			err := scan(&h.At, &h.Cost)
			if h.Cost > 0 {
				all = append(all, h)
			}
			return err
		})
		return r.err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return nil, nil // no table: nothing was ever saved
	}
	return all, err
}

func (r *reader) machines(ctx context.Context, args pgx.NamedArgs) (all []VMs, since time.Time) {
	r.all(ctx, machines, args, func(scan func(...any) error) error {
		var v VMs
		err := scan(&v.Profile, &v.Variant, &v.Cloud, &v.Type, &v.Zone, &v.Spot, &v.Created, &v.Taken, &v.Refused, &v.Hours, &v.Jobs, &v.Cost, &v.Used, &v.Unpriced)
		all = append(all, v)
		return err
	})
	if r.gone {
		r.all(ctx, "SELECT taken FROM history_steps WHERE step = @step", pgx.NamedArgs{"step": goneStep}, func(scan func(...any) error) error { return scan(&since) })
	}
	return all, since
}
