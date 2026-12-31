package history

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/michalwy/runner-fleet/internal/status"
)

// SaveAnswers is part of Store.
func (p *Postgres) SaveAnswers(ctx context.Context, answers []status.Answer) error {
	var all pgx.Batch
	for _, a := range answers {
		jobs, err := json.Marshal(a.Jobs)
		if err != nil {
			return err
		}
		all.Queue("INSERT INTO answers (fleet, url, at, jobs) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING", p.fleet, a.URL, a.At, string(jobs))
	}
	if all.Len() == 0 {
		return nil
	}
	return p.written(p.pool.SendBatch(ctx, &all).Close())
}

// Answers returns what SaveAnswers has saved since a time.
func (p *Postgres) Answers(ctx context.Context, since time.Time) ([]status.Answer, error) {
	rows, err := p.pool.Query(ctx, "SELECT url, at, jobs FROM answers WHERE fleet = $1 AND at >= $2 ORDER BY at", p.fleet, since)
	var all []status.Answer
	if err == nil {
		all, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (a status.Answer, err error) {
			var jobs []byte
			if err = row.Scan(&a.URL, &a.At, &jobs); err == nil {
				err = json.Unmarshal(jobs, &a.Jobs)
			}
			return a, err
		})
	}
	if e := (*pgconn.PgError)(nil); errors.As(err, &e) && e.Code == "42P01" {
		return nil, nil // no table: nothing was ever saved
	}
	return all, err
}
