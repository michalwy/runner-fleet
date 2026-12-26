package history

import "context"

// Steps is how many there are.
func Steps() int {
	all, _ := steps()
	return len(all)
}

// MigrateTo is Migrate of a version that knows only the first steps, and then some more.
func (p *Postgres) MigrateTo(ctx context.Context, first int, more ...string) error {
	all, err := steps()
	if err != nil {
		return err
	}
	all = all[:first:first]
	for _, sql := range more {
		all = append(all, step{"more", sql})
	}
	return p.migrate(ctx, all)
}
