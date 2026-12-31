package history

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/michalwy/runner-fleet/internal/status"
)

// Postgres is a store in a PostgreSQL database, version 14 or newer. Several fleets can share it.
type Postgres struct {
	fleet string
	pool  *pgxpool.Pool
}

// OpenPostgres takes the address of the database from a file, which it reads for every connection. So the file may change, and neither a missing
// file nor a database that does not answer is an error here: Migrate, Save and Report say it, and work as soon as it is right.
func OpenPostgres(ctx context.Context, fleet, urlFile string) (*Postgres, error) {
	read := func() (*pgxpool.Config, error) {
		b, err := os.ReadFile(urlFile)
		if err != nil {
			return nil, err
		}
		c, err := pgxpool.ParseConfig(strings.TrimSpace(string(b)))
		if err != nil || !strings.Contains(string(b), "://") {
			// The reason could repeat a part of the address, which has the password.
			return nil, fmt.Errorf("%s: need an address like postgresql://user:password@host:5432/database", urlFile)
		}
		if c.ConnConfig.ValidateConnect == nil { // another choice in the address wins
			c.ConnConfig.ValidateConnect = pgconn.ValidateConnectTargetSessionAttrsReadWrite // not a server that only copies another one
		}
		return c, nil
	}
	c, err := pgxpool.ParseConfig("postgresql://localhost") // only for the settings below
	if err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	c.MaxConns = 4
	c.ConnConfig.ConnectTimeout = 10 * time.Second
	c.BeforeConnect = func(_ context.Context, to *pgx.ConnConfig) error {
		now, err := read()
		if err != nil {
			return err
		}
		to.Config = now.ConnConfig.Config
		to.ConnectTimeout = 10 * time.Second
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	return &Postgres{fleet: fleet, pool: pool}, nil
}

// Close ends all connections.
func (p *Postgres) Close() { p.pool.Close() }

// written passes on how a change went. After a failure all connections are new: the one before may lead to a server that is not the main one any more.
func (p *Postgres) written(err error) error {
	if err != nil {
		p.pool.Reset()
	}
	return err
}

// orNull is for what is not known.
func orNull[T comparable](v T) any {
	var zero T
	if v == zero {
		return nil
	}
	return v
}

const (
	saveJob = `INSERT INTO jobs (fleet, runner, vm, repository, workflow, name, job, url, profile, cloud, result, ended, waited, ran, lost, repeated, given_up, event, branch, pull_request,
    cpu, cpu_wait, memory, memory_processes, memory_files, memory_with_cache, disk_written)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27)
ON CONFLICT (fleet, runner) DO UPDATE SET
    workflow = coalesce(excluded.workflow, jobs.workflow), cloud = coalesce(excluded.cloud, jobs.cloud), result = excluded.result, ended = excluded.ended,
    waited = coalesce(excluded.waited, jobs.waited), ran = coalesce(excluded.ran, jobs.ran),
    lost = excluded.lost OR jobs.lost, repeated = excluded.repeated OR jobs.repeated, given_up = excluded.given_up OR jobs.given_up,
    event = coalesce(excluded.event, jobs.event), branch = coalesce(excluded.branch, jobs.branch), pull_request = coalesce(excluded.pull_request, jobs.pull_request),
    cpu = coalesce(excluded.cpu, jobs.cpu), cpu_wait = coalesce(excluded.cpu_wait, jobs.cpu_wait), memory = coalesce(excluded.memory, jobs.memory),
    memory_processes = coalesce(excluded.memory_processes, jobs.memory_processes), memory_files = coalesce(excluded.memory_files, jobs.memory_files),
    memory_with_cache = coalesce(excluded.memory_with_cache, jobs.memory_with_cache), disk_written = coalesce(excluded.disk_written, jobs.disk_written)`
	saveVM = `INSERT INTO vms (fleet, name, profile, variant, cloud, type, zone, spot, slots, price, job_time, created, seen)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (fleet, name) DO UPDATE SET
    variant = coalesce(excluded.variant, vms.variant), slots = excluded.slots, price = coalesce(excluded.price, vms.price),
    job_time = coalesce(excluded.job_time, vms.job_time), created = least(excluded.created, vms.created), seen = greatest(excluded.seen, vms.seen)`
)

// Save is part of Store.
func (p *Postgres) Save(ctx context.Context, jobs []status.Job, vms []VM) error {
	var all pgx.Batch
	for _, v := range vms {
		all.Queue(saveVM, p.fleet, v.Name, v.Profile, orNull(v.Variant), v.Cloud, v.Type, v.Zone, v.Spot, v.Slots, orNull(v.Price), orNull(v.JobTime), v.Created, v.Seen)
	}
	for _, j := range jobs {
		all.Queue(saveJob, append([]any{p.fleet, j.Runner, vmOf(j.Runner), j.Repository, orNull(j.Workflow), j.Name, JobOf(j.Name), j.URL, j.Profile, orNull(j.Cloud), j.Result,
			j.Ended, orNull(j.Waited.Seconds()), orNull(j.Ran.Seconds()), j.Lost, j.Repeated, j.GivenUp, orNull(j.Trigger.Event), orNull(j.Trigger.Branch), orNull(j.Trigger.PR)},
			usageValues(j.Usage)...)...)
	}
	if all.Len() == 0 {
		return nil
	}
	return p.written(p.pool.SendBatch(ctx, &all).Close()) // all or nothing
}

// SaveGone is part of Store.
func (p *Postgres) SaveGone(ctx context.Context, taken map[string]time.Time, refused []status.Refused) error {
	var all pgx.Batch
	for _, name := range slices.Sorted(maps.Keys(taken)) {
		// The first answer is the best one.
		all.Queue("UPDATE vms SET taken = $3 WHERE fleet = $1 AND name = $2 AND taken IS NULL", p.fleet, name, taken[name])
	}
	for _, v := range refused {
		all.Queue(`INSERT INTO refused (fleet, vm, profile, variant, cloud, type, zone, spot, at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING`,
			p.fleet, v.VM, v.Profile, orNull(v.Variant), v.Cloud, v.Type, v.Zone, v.Spot, v.At)
	}
	if all.Len() == 0 {
		return nil
	}
	return p.written(p.pool.SendBatch(ctx, &all).Close())
}

const (
	saveElsewhere = `INSERT INTO elsewhere (fleet, id, repository, workflow, name, job, url, place, machine, runner, result, ended, waited, ran, cost, free, event, branch, pull_request, included)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
ON CONFLICT (fleet, id) DO UPDATE SET result = excluded.result, ended = excluded.ended, waited = excluded.waited, ran = excluded.ran, cost = coalesce(excluded.cost, elsewhere.cost),
    free = coalesce(excluded.free, elsewhere.free), event = coalesce(excluded.event, elsewhere.event), branch = coalesce(excluded.branch, elsewhere.branch),
    pull_request = coalesce(excluded.pull_request, elsewhere.pull_request), included = excluded.included`
	// saveFree is for what was saved before anybody looked.
	saveFree = `UPDATE elsewhere SET free = $3 AND place = $4 AND machine ~* $5 WHERE fleet = $1 AND repository = $2 AND free IS NULL`
	saveRead = `INSERT INTO elsewhere_read (fleet, repository, until) VALUES ($1, $2, $3)
ON CONFLICT (fleet, repository) DO UPDATE SET until = greatest(excluded.until, elsewhere_read.until)`
)

// SavePrices is part of Store.
func (p *Postgres) SavePrices(ctx context.Context, lines map[status.Machine][]status.PriceChange) error {
	var all pgx.Batch
	for m, line := range lines {
		for _, c := range line {
			all.Queue(`INSERT INTO spot_prices (fleet, cloud, type, zone, at, price) SELECT $1::text, $2::text, $3::text, $4::text, $5::timestamptz, $6::double precision
WHERE (SELECT price FROM spot_prices WHERE fleet = $1 AND cloud = $2 AND type = $3 AND zone = $4 AND at <= $5 ORDER BY at DESC LIMIT 1) IS DISTINCT FROM $6
ON CONFLICT DO NOTHING`, p.fleet, m.Cloud, m.Type, m.Zone, c.At, c.USD)
		}
	}
	if all.Len() == 0 {
		return nil
	}
	return p.written(p.pool.SendBatch(ctx, &all).Close())
}

// SaveElsewhere is part of Store.
func (p *Postgres) SaveElsewhere(ctx context.Context, jobs []status.Job, read map[string]time.Time, public map[string]bool) error {
	var all pgx.Batch
	for _, j := range jobs {
		var free any
		if !j.Unsure {
			free = j.Free
		}
		all.Queue(saveElsewhere, p.fleet, j.ID, j.Repository, orNull(j.Workflow), j.Name, JobOf(j.Name), j.URL, j.Place, j.Machine, j.Runner, j.Result, j.Ended,
			orNull(j.Waited.Seconds()), orNull(j.Ran.Seconds()), orNull(j.Cost+j.Saved), free,
			orNull(j.Trigger.Event), orNull(j.Trigger.Branch), orNull(j.Trigger.PR), j.Included)
	}
	for _, repository := range slices.Sorted(maps.Keys(public)) {
		all.Queue(saveFree, p.fleet, repository, public[repository], status.GitHubPlace, status.StandardRunners)
	}
	for _, repository := range slices.Sorted(maps.Keys(read)) {
		all.Queue(saveRead, p.fleet, repository, read[repository])
	}
	if all.Len() == 0 {
		return nil
	}
	return p.written(p.pool.SendBatch(ctx, &all).Close())
}

// settle keeps a cost that is known. As everywhere, each minute that began has its price.
const settle = `UPDATE elsewhere e SET place = n.place, cost = coalesce(e.cost, nullif(n.price * ceil(e.ran / 60), 0)), free = CASE WHEN n.price = 0 THEN true ELSE e.free END
FROM unnest($3::text[], $4::text[], $5::text[], $6::double precision[]) AS n (machine, runner, place, price)
WHERE e.fleet = $1 AND e.place = $2 AND e.machine = n.machine AND e.runner = n.runner`

// Settle is part of Store.
func (p *Postgres) Settle(ctx context.Context, unknown string, find Finder) error {
	rows, err := p.pool.Query(ctx, "SELECT DISTINCT machine, runner FROM elsewhere WHERE fleet = $1 AND place = $2", p.fleet, unknown)
	if err != nil {
		return p.written(err)
	}
	var machines, runners, places []string
	var prices []*float64
	var machine, runner string
	_, err = pgx.ForEachRow(rows, []any{&machine, &runner}, func() error {
		if place, price := find(machine, runner); place != "" {
			machines, runners, places, prices = append(machines, machine), append(runners, runner), append(places, place), append(prices, price)
		}
		return nil
	})
	if err == nil && len(places) > 0 {
		_, err = p.pool.Exec(ctx, settle, p.fleet, unknown, machines, runners, places, prices)
	}
	return p.written(err)
}

// Elsewhere is part of Store.
func (p *Postgres) Elsewhere(ctx context.Context, since time.Time) (all []status.Job, read map[string]time.Time, err error) {
	read = map[string]time.Time{}
	args := pgx.NamedArgs{"fleet": p.fleet, "from": since}
	err = pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := &reader{tx: tx}
		r.tables(ctx)
		r.all(ctx, `SELECT id, repository, coalesce(workflow, ''), name, url, place, machine, runner, result, ended, coalesce(waited, 0), coalesce(ran, 0), coalesce(/* cost */, 0), coalesce(/* free */, false), /* free */ IS NULL, /* included */, coalesce(/* saved */, 0), /* trigger */
FROM elsewhere WHERE fleet = @fleet AND ended >= @from ORDER BY ended DESC, id`, args, func(scan func(...any) error) error {
			var j status.Job
			var waited, ran float64
			err := scan(&j.ID, &j.Repository, &j.Workflow, &j.Name, &j.URL, &j.Place, &j.Machine, &j.Runner, &j.Result, &j.Ended, &waited, &ran, &j.Cost, &j.Free, &j.Unsure, &j.Included, &j.Saved,
				&j.Trigger.Event, &j.Trigger.Branch, &j.Trigger.PR)
			j.Waited, j.Ran = seconds(waited), seconds(ran)
			all = append(all, j)
			return err
		})
		r.all(ctx, "SELECT repository, until FROM elsewhere_read WHERE fleet = @fleet", args, func(scan func(...any) error) error {
			var repository string
			var until time.Time
			err := scan(&repository, &until)
			read[repository] = until
			return err
		})
		return r.err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return nil, nil, nil // no table: nothing was ever saved
	}
	return all, read, err
}

// Minutes returns how long the jobs elsewhere ran that ended in a time, for the limits of the places that jobs are sent to. Each began minute counts,
// as the places count it.
func (p *Postgres) Minutes(ctx context.Context, from, to time.Time) (all []status.Minutes, err error) {
	args := pgx.NamedArgs{"fleet": p.fleet, "from": from, "to": to}
	err = pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := &reader{tx: tx}
		r.tables(ctx)
		r.all(ctx, `SELECT place, machine, coalesce(/* free */, false), sum(ceil(ran / 60)) FROM elsewhere
WHERE fleet = @fleet AND ended >= @from AND ended < @to AND ran IS NOT NULL GROUP BY 1, 2, 3`, args, func(scan func(...any) error) error {
			var m status.Minutes
			err := scan(&m.Place, &m.Machine, &m.Free, &m.Minutes)
			all = append(all, m)
			return err
		})
		return r.err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return nil, nil // no table: nothing was ever saved
	}
	return all, err
}

// Forget is part of Store.
func (p *Postgres) Forget(ctx context.Context, before time.Time) error {
	if _, err := p.pool.Exec(ctx, "DELETE FROM jobs WHERE fleet = $1 AND ended < $2", p.fleet, before); err != nil {
		return p.written(err)
	}
	if _, err := p.pool.Exec(ctx, "DELETE FROM elsewhere WHERE fleet = $1 AND ended < $2", p.fleet, before); err != nil {
		return p.written(err)
	}
	if _, err := p.pool.Exec(ctx, "DELETE FROM refused WHERE fleet = $1 AND at < $2", p.fleet, before); err != nil {
		return p.written(err)
	}
	if _, err := p.pool.Exec(ctx, "DELETE FROM answers WHERE fleet = $1 AND at < $2", p.fleet, before); err != nil {
		return p.written(err)
	}
	// The last price before that time still holds after it.
	if _, err := p.pool.Exec(ctx, `DELETE FROM spot_prices old WHERE fleet = $1 AND at < $2
    AND EXISTS (SELECT FROM spot_prices WHERE (fleet, cloud, type, zone) = (old.fleet, old.cloud, old.type, old.zone) AND at > old.at AND at < $2)`, p.fleet, before); err != nil {
		return p.written(err)
	}
	_, err := p.pool.Exec(ctx, "DELETE FROM vms WHERE fleet = $1 AND seen < $2", p.fleet, before)
	return p.written(err)
}

// The jobs of a query. A job costs what its VM costs while it runs, divided by the slots of the VM: docs/watching.md, "What it costs".
//
// Those elsewhere have a place and no cloud. Their table is younger than the others, so it may be missing while a new version starts.
const (
	chosen = `WITH every AS (
    SELECT ''::text AS place, j.repository, coalesce(j.workflow, '') AS workflow, j.job, j.name, j.runner, j.url, j.result, j.ended, j.waited, j.ran, j.lost, j.repeated, j.given_up, j.profile,
        coalesce(v.cloud, j.cloud, '') AS cloud, coalesce(v.type, '') AS machine, v.price * j.ran / 3600 / v.slots AS cost, false AS free, false AS included, NULL::double precision AS saved, /* used */
    FROM jobs j LEFT JOIN vms v ON v.fleet = j.fleet AND v.name = j.vm
    WHERE j.fleet = @fleet AND j.ended >= @from AND j.ended < @to
    /* elsewhere */
), chosen AS (
    SELECT * FROM every WHERE (@where = '' OR @where = CASE place WHEN '' THEN 'fleet' ELSE place END) AND @repository IN ('', repository) AND @cloud IN ('', cloud) AND @machine IN ('', machine)
        AND (@result = '' OR result = @result OR (@result = 'lost' AND lost))
        AND (@job = '' OR (repository, workflow, job) = (@job_repository, @job_workflow, @job))
)
`
	others = `UNION ALL SELECT place, repository, coalesce(workflow, ''), job, name, runner, url, result, ended, waited, ran, false, false, false, '', '', machine, /* cost */, coalesce(/* free */, false), /* included */, /* saved */, NULL, NULL, NULL, NULL, NULL, NULL, NULL
    FROM elsewhere WHERE fleet = @fleet AND ended >= @from AND ended < @to`
)

const numbers = `count(*), count(*) FILTER (WHERE result = 'succeeded'), count(*) FILTER (WHERE result = 'failed'), count(*) FILTER (WHERE lost),
    coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY waited), 0), coalesce(percentile_cont(0.9) WITHIN GROUP (ORDER BY waited), 0),
    coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY ran) FILTER (WHERE result = 'succeeded'), 0),
    coalesce(percentile_cont(0.9) WITHIN GROUP (ORDER BY ran) FILTER (WHERE result = 'succeeded'), 0),
    coalesce(sum(cost), 0), count(cost), count(*) FILTER (WHERE free), count(*) FILTER (WHERE included), coalesce(sum(saved), 0), count(*) FILTER (WHERE place <> ''), coalesce(sum(cost) FILTER (WHERE place <> ''), 0),
    coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY waited) FILTER (WHERE place = ''), 0),
    count(*) FILTER (WHERE result = 'succeeded' AND cpu IS NOT NULL),
    coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY cpu / nullif(ran, 0)) FILTER (WHERE result = 'succeeded'), 0),
    coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY cpu / nullif(ran, 0)) FILTER (WHERE result = 'succeeded'), 0),
    coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY memory) FILTER (WHERE result = 'succeeded'), 0),
    coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY memory) FILTER (WHERE result = 'succeeded'), 0)`

func (n *Numbers) fields() []any {
	return []any{&n.Jobs, &n.Succeeded, &n.Failed, &n.Lost, &n.Waited, &n.LongWait, &n.Ran, &n.LongRun, &n.Cost, &n.Priced, &n.Free, &n.Included, &n.Saved, &n.Elsewhere, &n.ElsewhereCost, &n.FleetWaited,
		&n.WithUsage, &n.CPUs, &n.HighCPUs, &n.Memory, &n.HighMemory}
}

func (g *Group) key() []any {
	return []any{&g.Repository, &g.Workflow, &g.Name, &g.Place, &g.Cloud, &g.Machine}
}

// keys are the columns that make a group.
var keys = map[By]string{
	ByJob: "repository, workflow, job, ''::text, ''::text, ''::text", ByRepository: "repository, ''::text, ''::text, ''::text, ''::text, ''::text",
	ByMachine: "''::text, ''::text, ''::text, place, cloud, machine", ByPlace: "''::text, ''::text, ''::text, place, ''::text, ''::text",
}

// reader asks one question after the other until something fails.
type reader struct {
	tx     pgx.Tx
	err    error
	others bool // the table elsewhere is there
	free   bool // and it has this column
	// It and jobs have the columns of a trigger.
	trigger bool
	gone    bool // it is known which VMs were taken and refused
	prices  bool // the table spot_prices is there
	usage   bool // jobs has the columns of what they used
	// It has the column of the free minutes.
	included bool
}

// tables looks at what is there, because a new version may read before the first controller has brought the tables to what it needs.
func (r *reader) tables(ctx context.Context) {
	r.all(ctx, `SELECT to_regclass('elsewhere') IS NOT NULL, EXISTS (SELECT FROM pg_attribute WHERE attrelid = to_regclass('elsewhere') AND attname = 'free' AND NOT attisdropped),
    EXISTS (SELECT FROM pg_attribute WHERE attrelid = to_regclass('elsewhere') AND attname = 'event' AND NOT attisdropped),
    to_regclass('refused') IS NOT NULL, to_regclass('spot_prices') IS NOT NULL,
    EXISTS (SELECT FROM pg_attribute WHERE attrelid = to_regclass('jobs') AND attname = 'disk_written' AND NOT attisdropped),
    EXISTS (SELECT FROM pg_attribute WHERE attrelid = to_regclass('elsewhere') AND attname = 'included' AND NOT attisdropped)`, nil,
		func(scan func(...any) error) error {
			return scan(&r.others, &r.free, &r.trigger, &r.gone, &r.prices, &r.usage, &r.included)
		})
}

func (r *reader) all(ctx context.Context, sql string, args pgx.NamedArgs, row func(scan func(...any) error) error) {
	if r.err != nil {
		return
	}
	if r.others {
		sql = strings.Replace(sql, "/* elsewhere */", others, 1)
	}
	taken := "false"
	if r.gone {
		taken = "taken IS NOT NULL AND taken >= @from AND taken < @to"
		sql = strings.NewReplacer("/* refused */", refused, "/* existed */", existed).Replace(sql)
	}
	cost, free := "cost", "NULL::boolean"
	if r.free {
		cost, free = "CASE WHEN free THEN NULL ELSE cost END", "free"
	}
	included, saved := "false", "NULL::double precision"
	if r.included {
		cost, included, saved = "CASE WHEN free OR included THEN NULL ELSE cost END", "included", "CASE WHEN included THEN cost END"
	}
	trigger := "''::text, ''::text, 0"
	if r.trigger {
		trigger = "coalesce(event, ''), coalesce(branch, ''), coalesce(pull_request, 0)"
	}
	used, usage := "NULL::double precision AS cpu, NULL::double precision AS cpu_wait, NULL::bigint AS memory, NULL::bigint AS memory_processes, NULL::bigint AS memory_files, NULL::bigint AS memory_with_cache, NULL::bigint AS disk_written", noUsage
	if r.usage {
		used, usage = "j.cpu, j.cpu_wait, j.memory, j.memory_processes, j.memory_files, j.memory_with_cache, j.disk_written", usageColumns
	}
	sql = strings.NewReplacer("/* used */", used, "/* usage */", usage, "/* cost */", cost, "/* free */", free, "/* included */", included, "/* saved */", saved, "/* trigger */", trigger, "/* taken */", taken).Replace(sql)
	rows, err := r.tx.Query(ctx, sql, args)
	if err != nil {
		r.err = err
		return
	}
	defer rows.Close()
	for rows.Next() {
		if r.err = row(rows.Scan); r.err != nil {
			return
		}
	}
	r.err = rows.Err()
}

func (p *Postgres) args(q Query) pgx.NamedArgs {
	return pgx.NamedArgs{
		"fleet": p.fleet, "from": q.From, "to": q.To, "repository": q.Repository, "where": q.Where, "cloud": q.Cloud, "machine": q.Machine, "result": q.Result,
		"job_repository": q.Job.Repository, "job_workflow": q.Job.Workflow, "job": q.Job.Name,
	}
}

// Report is part of Store.
func (p *Postgres) Report(ctx context.Context, q Query) (*Report, error) {
	if keys[q.By] == "" || q.Step <= 0 || !q.From.Before(q.To) {
		return nil, errors.New("history: incomplete query")
	}
	var found *Report
	// All answers are about the same moment.
	err := pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (err error) {
		found, err = p.report(ctx, tx, q)
		return err
	})
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return &Report{}, nil // no table: nothing was ever saved
	}
	return found, err
}

func (p *Postgres) report(ctx context.Context, tx pgx.Tx, q Query) (*Report, error) {
	r, args, f := &reader{tx: tx}, p.args(q), &Report{}
	before := p.args(q.Before())
	one := func(sql string, args pgx.NamedArgs, to ...any) {
		r.all(ctx, sql, args, func(scan func(...any) error) error { return scan(to...) })
	}
	r.tables(ctx)
	var since *time.Time
	first := "SELECT min(ended) FROM jobs WHERE fleet = @fleet"
	if r.others {
		first = "SELECT least((" + first + "), (SELECT min(ended) FROM elsewhere WHERE fleet = @fleet))"
	}
	one(first, args, &since)
	if since != nil {
		f.Since = *since
	}
	one(chosen+"SELECT "+numbers+" FROM chosen", args, f.Now.fields()...)
	one(chosen+"SELECT "+numbers+" FROM chosen", before, f.Before.fields()...)

	args["step"] = q.Step
	r.all(ctx, chosen+"SELECT date_bin(@step, ended, @from), "+numbers+" FROM chosen GROUP BY 1 ORDER BY 1", args, func(scan func(...any) error) error {
		var s Step
		err := scan(append([]any{&s.Start}, s.fields()...)...)
		f.Steps = append(f.Steps, s)
		return err
	})
	groups := func(by By) (all []Group) {
		r.all(ctx, chosen+"SELECT "+keys[by]+", array_agg(DISTINCT cloud || '|' || place), "+numbers+" FROM chosen GROUP BY 1, 2, 3, 4, 5, 6", args, func(scan func(...any) error) error {
			var g Group
			var spots []string
			err := scan(slices.Concat(g.key(), []any{&spots}, g.fields())...)
			for _, s := range spots {
				in, place, _ := strings.Cut(s, "|")
				g.Spots = append(g.Spots, Spot{in, place})
			}
			all = append(all, g)
			return err
		})
		return all
	}
	f.Groups = groups(q.By)
	f.trends(ctx, r, q, args)
	if q.Job != (JobID{}) {
		f.Machines = groups(ByMachine)
		f.Slowest = jobs(ctx, r, args, "ran DESC NULLS LAST")
	}
	f.Last = jobs(ctx, r, args, "ended DESC")
	f.compare(q, middles(ctx, r, args), middles(ctx, r, before))
	if q.By == ByMachine {
		configured(ctx, r, args, f.Groups)
		measure(f.Groups, f.places, enough)
	}
	if q.All() {
		one(`SELECT coalesce(sum(price * extract(epoch FROM least(seen, @to) - greatest(created, @from)) / 3600), 0)::double precision, count(*) FILTER (WHERE price IS NULL)
FROM vms WHERE fleet = @fleet AND seen >= @from AND created < @to AND @cloud IN ('', cloud) AND @machine IN ('', type)`, args, &f.VMCost, &f.Unpriced)
		f.VMs, f.GoneSince = r.machines(ctx, args)
	}
	choices := func(sql string, to *[]string) {
		r.all(ctx, chosen+"SELECT DISTINCT "+sql+" FROM every WHERE "+sql+" <> '' ORDER BY 1", args, func(scan func(...any) error) error {
			var s string
			err := scan(&s)
			*to = append(*to, s)
			return err
		})
	}
	choices("repository", &f.Repositories)
	choices("place", &f.Places)
	choices("cloud", &f.Clouds)
	choices("machine", &f.MachineTypes)
	r.all(ctx, chosen+"SELECT DISTINCT repository, workflow, job FROM every WHERE @repository IN ('', repository) ORDER BY 1, 3, 2", args, func(scan func(...any) error) error {
		var j JobID
		err := scan(&j.Repository, &j.Workflow, &j.Name)
		f.Jobs = append(f.Jobs, j)
		return err
	})
	return f, r.err
}

// configured adds the last job_time of each machine.
func configured(ctx context.Context, r *reader, args pgx.NamedArgs, machines []Group) {
	r.all(ctx, `SELECT DISTINCT ON (cloud, type) cloud, type, job_time FROM vms
WHERE fleet = @fleet AND seen >= @from AND created < @to AND job_time IS NOT NULL ORDER BY cloud, type, seen DESC`, args, func(scan func(...any) error) error {
		var in, machine string
		var t float64
		err := scan(&in, &machine, &t)
		for i := range machines {
			if g := &machines[i]; g.Place == "" && g.Cloud == in && g.Machine == machine {
				g.JobTime = t
			}
		}
		return err
	})
}

// trends adds the run time of each group in each step.
func (f *Report) trends(ctx context.Context, r *reader, q Query, args pgx.NamedArgs) {
	steps := int((q.To.Sub(q.From) + q.Step - 1) / q.Step)
	index := map[place]int{}
	for i := range f.Groups {
		f.Groups[i].Trend = make([]float64, steps)
		index[f.Groups[i].place()] = i
	}
	r.all(ctx, chosen+"SELECT "+keys[q.By]+", date_bin(@step, ended, @from), percentile_cont(0.5) WITHIN GROUP (ORDER BY ran) FROM chosen"+
		" WHERE result = 'succeeded' AND ran IS NOT NULL GROUP BY 1, 2, 3, 4, 5, 6, 7", args, func(scan func(...any) error) error {
		var g Group
		var start time.Time
		var ran float64
		err := scan(append(g.key(), &start, &ran)...)
		if i, ok := index[g.place()]; ok && err == nil {
			f.Groups[i].Trend[int(start.Sub(q.From)/q.Step)] = ran
		}
		return err
	})
}

// listed is how many jobs a report has.
const listed = 50

func jobs(ctx context.Context, r *reader, args pgx.NamedArgs, order string) (all []Job) {
	r.all(ctx, chosen+`SELECT repository, workflow, name, runner, url, result, ended, coalesce(waited, 0), coalesce(ran, 0), lost, repeated, given_up, profile, place, cloud, machine, coalesce(cost, 0), free, included, coalesce(saved, 0), `+usageColumns+`
FROM chosen ORDER BY `+order+fmt.Sprintf(", runner LIMIT %d", listed), args, func(scan func(...any) error) error {
		var j Job
		var waited, ran float64
		err := scan(append([]any{&j.Repository, &j.Workflow, &j.Name, &j.Runner, &j.URL, &j.Result, &j.Ended, &waited, &ran, &j.Lost, &j.Repeated, &j.GivenUp, &j.Profile, &j.Place, &j.Cloud,
			&j.Machine, &j.Cost, &j.Free, &j.Included, &j.Saved}, usageFields(&j.Usage)...)...)
		j.Waited, j.Ran = time.Duration(waited*float64(time.Second)), time.Duration(ran*float64(time.Second))
		all = append(all, j)
		return err
	})
	return all
}

// place is a job on a kind of machine.
type place struct {
	JobID
	Place, Cloud, Machine string
}

func (g Group) place() place { return place{g.JobID, g.Place, g.Cloud, g.Machine} }

type middle struct {
	jobs int
	ran  float64
}

// middles returns the run time of each job on each kind of machine.
func middles(ctx context.Context, r *reader, args pgx.NamedArgs) map[place]middle {
	all := map[place]middle{}
	r.all(ctx, chosen+`SELECT repository, workflow, job, place, cloud, machine, count(*), percentile_cont(0.5) WITHIN GROUP (ORDER BY ran) FROM chosen
WHERE result = 'succeeded' AND ran > 0 GROUP BY 1, 2, 3, 4, 5, 6`, args, func(scan func(...any) error) error {
		var at place
		var m middle
		err := scan(&at.Repository, &at.Workflow, &at.Name, &at.Place, &at.Cloud, &at.Machine, &m.jobs, &m.ran)
		all[at] = m
		return err
	})
	return all
}

// enough is how many runs of a job are needed to compare it.
const enough = 3

// mean is that of factors, each with a weight.
type mean struct{ sum, weight float64 }

func (m *mean) add(factor float64, jobs int) {
	m.sum, m.weight = m.sum+math.Log(factor)*float64(jobs), m.weight+float64(jobs)
}

func (m mean) value() float64 {
	if m.weight == 0 {
		return 0
	}
	return math.Exp(m.sum / m.weight)
}

// compare finds out how the run time changed. It compares each job only with itself on the same kind of machine: otherwise a faster machine
// would look like a faster job.
func (f *Report) compare(q Query, now, before map[place]middle) {
	var all mean
	groups := map[place]*mean{}
	for at, n := range now {
		b := before[at]
		if n.jobs < enough || b.jobs < enough {
			continue
		}
		key := place{JobID: at.JobID}
		switch q.By {
		case ByRepository:
			key.JobID = JobID{Repository: at.Repository}
		case ByMachine:
			key = place{Place: at.Place, Cloud: at.Cloud, Machine: at.Machine}
		case ByPlace:
			key = place{Place: at.Place}
		}
		if groups[key] == nil {
			groups[key] = &mean{}
		}
		groups[key].add(n.ran/b.ran, n.jobs)
		all.add(n.ran/b.ran, n.jobs)
	}
	f.Change = all.value()
	for i := range f.Groups {
		g := &f.Groups[i]
		if m := groups[g.place()]; m != nil {
			g.Change = m.value()
		}
	}
	f.places = now
}

// measure compares the machines by the jobs that ran on them and on the one of the fleet that has had most jobs. It returns how many jobs each comparison rests on.
func measure(machines []Group, places map[place]middle, least int) []int {
	runs := make([]int, len(machines))
	most := -1
	for i, g := range machines {
		if g.Machine != "" && g.Place == "" && (most < 0 || cmp.Or(cmp.Compare(g.Jobs, machines[most].Jobs), cmp.Compare(machines[most].Cloud+machines[most].Machine, g.Cloud+g.Machine)) > 0) {
			most = i
		}
	}
	if most < 0 {
		return runs
	}
	of := machines[most]
	for i := range machines {
		g := &machines[i]
		var m mean
		for at, n := range places {
			with := places[place{at.JobID, "", of.Cloud, of.Machine}]
			if at.Place == g.Place && at.Cloud == g.Cloud && at.Machine == g.Machine && g.Machine != "" && n.jobs >= least && with.jobs >= least {
				m.add(n.ran/with.ran, n.jobs)
				runs[i] += n.jobs
			}
		}
		g.Measured = m.value() * cmp.Or(of.JobTime, 1)
	}
	return runs
}
