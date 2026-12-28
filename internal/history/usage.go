package history

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/michalwy/runner-fleet/internal/status"
)

// usageColumns are those of a job in the order of usageFields.
const usageColumns = "coalesce(cpu, 0), coalesce(cpu_wait, 0), coalesce(memory, 0), coalesce(memory_processes, 0), coalesce(memory_files, 0), coalesce(memory_with_cache, 0), coalesce(disk_written, 0)"

// noUsage stands for them while the tables do not have them yet.
const noUsage = "0::double precision, 0::double precision, 0::bigint, 0::bigint, 0::bigint, 0::bigint, 0::bigint"

func usageFields(u *status.Usage) []any {
	return []any{&u.CPU, &u.CPUWait, &u.Memory, &u.Processes, &u.Files, &u.WithCache, &u.Written}
}

// usageValues are the same for saving.
func usageValues(u status.Usage) []any {
	files := orNull(u.Files)
	if u.Processes > 0 {
		files = u.Files // none is known too
	}
	return []any{orNull(u.CPU), orNull(u.CPUWait), orNull(u.Memory), orNull(u.Processes), files, orNull(u.WithCache), orNull(u.Written)}
}

// JobUsage is what the runs of a job used, for monitoring.
type JobUsage struct {
	JobID
	Runs         int          // that succeeded, and of which it is known
	Middle, High status.Usage // of each number by itself: the middle value, and what one of twenty exceeds
}

// usage returns it for the jobs with enough runs, those with most runs first.
func usage(ctx context.Context, r *reader, args pgx.NamedArgs) (all []JobUsage) {
	if !r.usage {
		return nil
	}
	const both = `percentile_cont(ARRAY[0.5, 0.95]) WITHIN GROUP (ORDER BY `
	r.all(ctx, `SELECT repository, coalesce(workflow, ''), job, count(*), `+both+`cpu), `+both+`cpu_wait), `+both+`memory), `+both+`memory_processes), `+both+`memory_files), `+
		both+`memory_with_cache), `+both+`disk_written) FROM jobs
WHERE fleet = @fleet AND ended >= @from AND ended < @to AND result = 'succeeded' AND cpu IS NOT NULL
GROUP BY 1, 2, 3 HAVING count(*) >= @least ORDER BY 4 DESC, 1, 2, 3 LIMIT @most`, args, func(scan func(...any) error) error {
		var u JobUsage
		var found [7][]float64 // empty if no run has it
		to := []any{&u.Repository, &u.Workflow, &u.Name, &u.Runs}
		for i := range found {
			to = append(to, &found[i])
		}
		err := scan(to...)
		for i, of := range []*status.Usage{&u.Middle, &u.High} {
			for k, field := range usageFields(of) {
				if len(found[k]) != 2 {
					continue
				}
				switch field := field.(type) {
				case *float64:
					*field = found[k][i]
				case *int64:
					*field = int64(found[k][i])
				}
			}
		}
		all = append(all, u)
		return err
	})
	return all
}
