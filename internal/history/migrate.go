package history

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
)

// The steps to the tables of this version, in the order of their names. A step that was merged never changes, and a step only adds, because older
// controllers go on with the same tables: docs/design.md, "Earlier versions".
//
//go:embed migrations/*.sql
var migrations embed.FS

// step is a part of the way.
type step struct{ name, sql string }

func steps() ([]step, error) {
	names, err := fs.Glob(migrations, "migrations/*.sql") // sorted
	if err != nil {
		return nil, err
	}
	var all []step
	for _, name := range names {
		sql, err := migrations.ReadFile(name)
		if err != nil {
			return nil, err
		}
		all = append(all, step{name, string(sql)})
	}
	return all, nil
}

// Migrate is part of Store.
func (p *Postgres) Migrate(ctx context.Context) error {
	all, err := steps()
	if err != nil {
		return err
	}
	return p.migrate(ctx, all)
}

// migrate takes the steps that the database does not have yet. The number of a step is its place, from 1.
func (p *Postgres) migrate(ctx context.Context, all []step) error {
	for {
		done := false
		err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
			// Only one controller at a time. What waits longer for a lock gives up and is tried again later.
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '10s'"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(7238114590217)"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS history_steps (step integer PRIMARY KEY, taken timestamptz NOT NULL DEFAULT now())"); err != nil {
				return err
			}
			var has int
			if err := tx.QueryRow(ctx, "SELECT coalesce(max(step), 0) FROM history_steps").Scan(&has); err != nil {
				return err
			}
			if has >= len(all) { // more if a newer version was here
				done = true
				return nil
			}
			next := all[has]
			if _, err := tx.Exec(ctx, next.sql); err != nil {
				return fmt.Errorf("%s: %w", next.name, err)
			}
			_, err := tx.Exec(ctx, "INSERT INTO history_steps (step) VALUES ($1)", has+1)
			return err
		})
		if err != nil {
			return p.written(fmt.Errorf("tables of the history: %w", err))
		}
		if done {
			return nil
		}
	}
}
