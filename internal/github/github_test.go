package github_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func open(t *testing.T, w *pretend.World, name string) (*github.Repository, error) {
	t.Helper()
	at := github.Address{Web: w.URL, API: w.URL + "/api/v3"}
	return github.Open(t.Context(), at, github.App{ID: 1, Key: pretend.AppKey()}, name, w.Client, slog.New(slog.DiscardHandler))
}

func scaleSet(t *testing.T, w *pretend.World) *github.ScaleSet {
	t.Helper()
	r, err := open(t, w, "example/app")
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.ScaleSet(t.Context(), "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func listen(t *testing.T, s *github.ScaleSet) <-chan github.Update {
	t.Helper()
	news := make(chan github.Update, 100)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Listen(ctx, func(u github.Update) { news <- u }); !errors.Is(err, context.Canceled) {
			t.Errorf("listening ended: %v", err)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return news
}

func TestOneJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		s := scaleSet(t, w)
		s.SetCapacity(2)
		news := listen(t, s)
		if u := <-news; u.Wanted != 0 {
			t.Errorf("at the start: %+v", u)
		}
		w.GitHub.Queue("test", "fleet", 10*time.Minute)
		if u := <-news; u.Wanted != 1 {
			t.Errorf("after the job was queued: %+v", u)
		}
		time.Sleep(3 * time.Second)
		id, config, err := s.NewRunner(t.Context(), "example-1")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = w.GitHub.Run(context.Background(), config, func() {}) }()
		if u := <-news; u.Wanted != 1 || len(u.Started) != 1 || u.Started[0].Runner != "example-1" || u.Started[0].AtLeast != 3*time.Second {
			t.Errorf("after the start: %+v", u)
		}
		if err := s.RemoveRunner(t.Context(), id); !errors.Is(err, github.ErrBusy) {
			t.Errorf("removing a runner with a job: %v", err)
		}
		if u := <-news; u.Wanted != 0 || len(u.Finished) != 1 || u.Finished[0] != (github.Finished{
			Runner: "example-1", Job: github.Job{Name: "test", Run: 1}, Result: "succeeded", At: time.Now().UTC(),
			Began: time.Now().UTC().Add(-10 * time.Minute), Ran: 10 * time.Minute, Wait: github.Wait{AtLeast: 3 * time.Second},
		}) {
			t.Errorf("after the end: %+v", u)
		}
		if err := s.RemoveRunner(t.Context(), id); err != nil {
			t.Errorf("removing a runner that is gone: %v", err)
		}
	})
}

func TestCapacityArrivesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		s := scaleSet(t, w)
		news := listen(t, s)
		<-news
		w.GitHub.Queue("test", "fleet", time.Minute)
		time.Sleep(3 * time.Minute)
		select {
		case u := <-news:
			t.Fatalf("news without capacity: %+v", u)
		default:
		}
		begin := time.Now()
		s.SetCapacity(1)
		if u := <-news; u.Wanted != 1 {
			t.Errorf("with capacity: %+v", u)
		}
		if took := time.Since(begin); took > time.Second {
			t.Errorf("GitHub heard of the capacity after %s", took)
		}
	})
}

func TestScaleSetIsReused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		<-listen(t, scaleSet(t, w))
		// The same scale set, so there is one session already, and only one is allowed.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		err := scaleSet(t, w).Listen(ctx, func(github.Update) {})
		if err == nil || !strings.Contains(err.Error(), "another controller") {
			t.Errorf("a second listener: %v", err)
		}
	})
}

func TestPrivate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		r, err := open(t, w, "example/app")
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range []bool{true, false} {
			w.GitHub.SetPublic("example/app", !private)
			if got, err := r.IsPrivate(t.Context()); err != nil || got != private {
				t.Errorf("got %v, %v, want %v", got, err, private)
			}
		}
	})
}

func TestOpenFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		if _, err := open(t, w, "example/other"); err == nil || !strings.Contains(err.Error(), "not installed for example/other") {
			t.Errorf("without an installation: %v", err)
		}
		_, err := github.Open(t.Context(), github.Public, github.App{ID: 1, Key: []byte("SECRET")}, "example/app", w.Client, nil)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("with a broken key: %v", err)
		}
	})
}

func TestLostNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		s := scaleSet(t, w)
		s.SetCapacity(1)
		news := listen(t, s)
		<-news
		j := w.GitHub.Queue("test", "fleet", time.Minute)
		if u := <-news; u.Wanted != 1 {
			t.Fatalf("after the job was queued: %+v", u)
		}
		w.GitHub.Mute = true
		w.GitHub.Cancel(j)
		begin := time.Now()
		if u := <-news; u.Wanted != 0 {
			t.Errorf("after the lost news: %+v", u)
		}
		if took := time.Since(begin); took > 11*time.Minute {
			t.Errorf("the old number was believed for %s", took)
		}
	})
}
