package elsewhere

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

// Account is one with repositories that are looked at although they cannot use the fleet.
type Account struct {
	Owner string
	Open  func() (*github.Account, error)
}

// found is what is known about the repositories of an account.
type found struct {
	account *github.Account
	at      time.Time // of the last answer
	warned  map[string]bool
}

// find asks which repositories there are. New ones come and others go while the controller runs.
func (w *Watcher) find(ctx context.Context, now time.Time) (problem string) {
	for _, a := range w.Accounts {
		f := w.found[a.Owner]
		if f == nil {
			f = &found{warned: map[string]bool{}}
			w.found[a.Owner] = f
		}
		if now.Sub(f.at) < again {
			continue
		}
		if stop := w.stopped(now); stop != "" {
			return stop
		}
		names, err := w.names(ctx, a, f)
		of := Repository{Name: a.Owner + "/*"} // no repository has such a name
		if err != nil {
			problem = w.failed(ctx, &repo{Repository: of}, now, err)
			continue
		}
		f.at = now
		if w.fails[of.Name] {
			w.fails[of.Name] = false
			w.Log.Info("the jobs outside the fleet can be read again", "repository", of.Name)
		}
		w.adopt(a, f, names)
	}
	return problem
}

func (w *Watcher) names(ctx context.Context, a Account, f *found) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	if f.account == nil {
		account, err := a.Open()
		if err != nil {
			return nil, err
		}
		f.account = account
	}
	names, calls, err := f.account.Repositories(ctx)
	w.calls -= float64(calls)
	return names, err
}

// ask looks how many calls the fleet has left. It is only for people, so a failure is no problem: then nobody knows it.
func (w *Watcher) ask(ctx context.Context) (all []status.Left) {
	ctx, cancel := context.WithTimeout(ctx, shortTime)
	defer cancel()
	for _, a := range w.Fleets {
		account, err := a.Open()
		if err != nil {
			continue
		}
		if calls, until, err := account.Left(ctx); err == nil {
			all = append(all, status.Left{Owner: a.Owner, Calls: calls, Until: until})
		}
	}
	return all
}

// adopt looks at those that the configuration wants, and no longer at those that are gone.
func (w *Watcher) adopt(a Account, f *found, names []string) {
	names = slices.DeleteFunc(names, func(name string) bool {
		return !slices.ContainsFunc(w.Config.Repositories, func(pattern string) bool { return fits(pattern, name) }) ||
			slices.ContainsFunc(w.Repositories, func(r Repository) bool { return strings.EqualFold(r.Name, name) })
	})
	w.repos = slices.DeleteFunc(w.repos, func(r *repo) bool {
		return r.watched && strings.EqualFold(path.Dir(r.Name), a.Owner) && !slices.Contains(names, r.Name)
	})
	for _, name := range names {
		if slices.ContainsFunc(w.repos, func(r *repo) bool { return r.Name == name }) {
			continue
		}
		r := newRepo(Repository{Name: name, Open: func(context.Context) (*github.Reader, error) { return f.account.Reader(name), nil }})
		r.watched = true
		r.recall(w.past)
		w.repos = append(w.repos, r)
	}
	for _, wanted := range w.Config.Repositories {
		known := func(name string) bool { return strings.EqualFold(name, wanted) }
		if !strings.EqualFold(path.Dir(wanted), a.Owner) || strings.HasSuffix(wanted, "/*") || f.warned[wanted] || slices.ContainsFunc(names, known) ||
			slices.ContainsFunc(w.Repositories, func(r Repository) bool { return known(r.Name) }) {
			continue
		}
		f.warned[wanted] = true
		w.Log.Warn("a repository of elsewhere.repositories cannot be read: the GitHub App does not see it, or it is archived", "repository", wanted)
	}
}
