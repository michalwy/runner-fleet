package history_test

import (
	"context"
	"log/slog"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

func TestAnswers(t *testing.T) {
	file := database(t)
	p, other := open(t, "example", file), open(t, "other", file)
	if all, err := p.Answers(t.Context(), now.Add(-time.Hour)); err != nil || all != nil {
		t.Errorf("before the first step: %+v, %v", all, err)
	}
	migrate(t, p)
	old := status.Answer{URL: "https://github.com/example/app/actions/runs/1", At: now.Add(-3 * time.Hour), Jobs: []status.Sent{{Name: "e2e", Kind: "test", Place: "fleet", Fleet: true, Label: "fleet", Jobs: 2}}}
	young := status.Answer{URL: old.URL, At: now.Add(-time.Hour), Jobs: []status.Sent{{Name: "e2e", Kind: "test", Place: "GitHub", Label: "ubuntu-24.04", Jobs: 2}}}
	for range 2 { // the second time after a restart
		if err := p.SaveAnswers(t.Context(), []status.Answer{young, old}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(p *history.Postgres, ago time.Duration, want ...status.Answer) {
		t.Helper()
		all, err := p.Answers(t.Context(), now.Add(-ago))
		for i := range all {
			all[i].At = all[i].At.UTC()
		}
		if err != nil || len(all) != len(want) || len(want) > 0 && !reflect.DeepEqual(all, want) {
			t.Errorf("%+v, %v, want %+v", all, err, want)
		}
	}
	check(p, 4*time.Hour, old, young)
	check(p, 2*time.Hour, young)
	check(other, 4*time.Hour)
	if err := p.Forget(t.Context(), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(p, 4*time.Hour, young)
}

// Nobody else knows the answers, so the last ones are saved when the controller ends.
func TestRecordAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &memory{jobs: map[string]status.Job{}, vms: map[string]history.VM{}}
		answers := []status.Answer{{URL: "a", At: time.Now()}}
		r := history.Recorder{
			Store: m, Fleet: func() status.Fleet { return status.Fleet{Active: true, Now: time.Now()} }, Keep: time.Hour, Log: slog.New(slog.DiscardHandler),
			Answers: func() []status.Answer { m.Lock(); defer m.Unlock(); return answers },
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		time.Sleep(time.Minute + time.Second)
		m.Lock()
		if len(m.answers) != 1 {
			t.Errorf("%d answers saved, want one, once", len(m.answers))
		}
		answers = append(answers, status.Answer{URL: "b", At: time.Now()})
		m.Unlock()
		cancel()
		<-done
		if len(m.answers) != 2 || m.answers[1].URL != "b" {
			t.Errorf("after the end: %+v", m.answers)
		}
	})
}
