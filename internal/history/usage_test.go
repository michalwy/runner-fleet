package history_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestUsage(t *testing.T) {
	p := open(t, "example", database(t))
	if err := p.MigrateTo(t.Context(), 6); err != nil { // a new version may read before the tables are ready
		t.Fatal(err)
	}
	if s, err := p.Speed(t.Context(), now); err != nil || s.Usage != nil {
		t.Errorf("with older tables: %+v, %v", s, err)
	}
	if _, err := p.Day(t.Context(), now); err != nil {
		t.Error(err)
	}
	migrate(t, p)
	var jobs []status.Job
	add := func(name string, i int, result string, u status.Usage) {
		jobs = append(jobs, status.Job{Name: name, Repository: "example/app", Runner: fmt.Sprintf("example-1-%s%d", name, i), Result: result, Ended: now.Add(-time.Hour), Ran: 100 * time.Second, Usage: u})
	}
	for i := range 21 {
		n := int64(i + 1)
		add("test", i, "succeeded", status.Usage{CPU: 10 * float64(n), Memory: n << 30, Processes: n << 30})
	}
	add("test", 30, "failed", status.Usage{CPU: 1e6, Memory: 1 << 50, Processes: 1 << 50})
	add("test", 31, "succeeded", status.Usage{}) // not known, and not nothing
	for i := range 9 {
		add("rare", i, "succeeded", status.Usage{CPU: 1})
	}
	if err := p.Save(t.Context(), jobs, nil); err != nil {
		t.Fatal(err)
	}
	s, err := p.Speed(t.Context(), now)
	if err != nil || len(s.Usage) != 1 {
		t.Fatalf("%+v, %v", s, err)
	}
	u := s.Usage[0]
	if u.Name != "test" || u.Runs != 21 || u.Middle != (status.Usage{CPU: 110, Memory: 11 << 30, Processes: 11 << 30}) || u.High != (status.Usage{CPU: 200, Memory: 20 << 30, Processes: 20 << 30}) {
		t.Errorf("%+v", u)
	}
	r := report(t, p, month())
	for _, g := range r.Groups {
		if g.Name == "test" && (g.WithUsage != 21 || g.Memory != 11<<30 || g.HighMemory != 20<<30) {
			t.Errorf("%+v", g.Numbers)
		} else if g.Name == "test" {
			near(t, "processors", g.CPUs, 1.1)
		}
	}

	// A controller that has not heard it saves the job again.
	jobs[0].Usage = status.Usage{}
	if err := p.Save(t.Context(), jobs[:1], nil); err != nil {
		t.Fatal(err)
	}
	past, err := p.Day(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range past.Jobs {
		if want := (status.Usage{CPU: 10, Memory: 1 << 30, Processes: 1 << 30}); j.Runner == jobs[0].Runner && j.Usage != want {
			t.Errorf("after the second time: %+v", j.Usage)
		}
	}
}
