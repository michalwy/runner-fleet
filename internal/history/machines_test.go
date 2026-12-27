package history_test

import (
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

func TestMachines(t *testing.T) {
	p := open(t, "example", database(t))
	if all, since, err := p.Machines(t.Context(), now.Add(-24*time.Hour), now); err != nil || len(all) != 0 || !since.IsZero() {
		t.Errorf("without tables: %+v, %v, %v", all, since, err)
	}
	if sum, first, err := p.Spent(t.Context(), now.Add(-24*time.Hour), now); err != nil || sum != (history.VMs{}) || !first.IsZero() {
		t.Errorf("without tables: %+v, %v, %v", sum, first, err)
	}
	if hours, err := p.Hourly(t.Context(), now.Add(-24*time.Hour), now); err != nil || len(hours) != 0 {
		t.Errorf("without tables: %+v, %v", hours, err)
	}
	migrate(t, p)
	if _, first, err := p.Spent(t.Context(), now.Add(-24*time.Hour), now); err != nil || !first.IsZero() {
		t.Errorf("without VMs: %v, %v", first, err)
	}
	slow, fast := machine("google", "slow-8"), machine("aws", "fast-8")
	vm := func(name string, m status.Machine, price float64, from, until time.Duration) history.VM {
		return history.VM{Name: name, Profile: "fleet", Variant: "cheap", Machine: m, Slots: 2, Price: price, Created: now.Add(-from), Seen: now.Add(-until)}
	}
	job := func(runner string, ended, ran time.Duration) status.Job {
		return status.Job{Name: "test", Repository: "example/app", Profile: "fleet", Runner: runner, Result: "succeeded", Ended: now.Add(-ended), Ran: ran}
	}
	vms := []history.VM{
		vm("example-1", slow, 1, 26*time.Hour, 22*time.Hour), // half of it in the last day
		vm("example-2", slow, 1, 10*time.Hour, 8*time.Hour),
		vm("example-3", fast, 0, 3*time.Hour, time.Hour), // of an unknown price
		vm("example-4", slow, 1, 60*time.Hour, 50*time.Hour),
	}
	jobs := []status.Job{job("example-1-a", 25*time.Hour, time.Hour), job("example-2-a", 9*time.Hour, time.Hour), job("example-2-b", 8*time.Hour, time.Hour), job("example-3-a", time.Hour, time.Hour)}
	if err := p.Save(t.Context(), jobs, vms); err != nil {
		t.Fatal(err)
	}
	none := status.Refused{VM: "example-5", Profile: "fleet", Variant: "cheap", Machine: fast, At: now.Add(-2 * time.Hour)}
	never := none
	never.VM, never.Type, never.At = "example-6", "big-8", now.Add(-time.Hour)
	before := none
	before.VM, before.At = "example-7", now.Add(-30*time.Hour)
	vms[3].Name, vms[3].Created, vms[3].Seen = none.VM, none.At, none.At // a list of the cloud had it for a moment
	if err := p.Save(t.Context(), nil, vms[3:]); err != nil {
		t.Fatal(err)
	}
	taken := map[string]time.Time{"example-2": now.Add(-8 * time.Hour), "example-4": now.Add(-50 * time.Hour), "other-1": now}
	for range 2 { // again after a restart
		if err := p.SaveGone(t.Context(), taken, []status.Refused{none, never, before}); err != nil {
			t.Fatal(err)
		}
		taken["example-2"] = now.Add(-time.Minute)
	}
	all, since, err := p.Machines(t.Context(), now.Add(-24*time.Hour), now)
	if err != nil || since.IsZero() || len(all) != 3 {
		t.Fatalf("%+v, %v, %v", all, since, err)
	}
	big, quick, usual := all[0], all[1], all[2] // by cloud and type
	var sum history.VMs
	for _, v := range all {
		sum.Add(v)
	}
	if spent, first, err := p.Spent(t.Context(), now.Add(-24*time.Hour), now); err != nil || spent != sum || !first.Equal(now.Add(-60*time.Hour)) {
		t.Errorf("spent: %+v since %v, %v, want %+v", spent, first, err, sum)
	}
	hours, err := p.Hourly(t.Context(), now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for i, h := range hours {
		if total += h.Cost; !h.At.Equal(h.At.Truncate(time.Hour)) || h.Cost <= 0 || h.Cost > 1.0001 || i > 0 && !h.At.After(hours[i-1].At) {
			t.Errorf("%+v", hours)
		}
	}
	near(t, "each hour", total, sum.Cost)
	if big.Type != "big-8" || big.Refused != 1 || big.Created != 0 || big.Unpriced != 0 || big.Hours != 0 {
		t.Errorf("%+v", big)
	}
	if quick.Refused != 1 || quick.Created != 1 || quick.Taken != 0 || quick.Jobs != 1 || quick.Unpriced != 1 || quick.Cost != 0 || quick.Unused() != 0 {
		t.Errorf("%+v", quick)
	}
	near(t, "hours", quick.Hours, 2)
	if usual.Created != 1 || usual.Taken != 1 || usual.Refused != 0 || usual.Jobs != 2 || usual.Variant != "cheap" || usual.Machine != slow {
		t.Errorf("%+v", usual)
	}
	near(t, "hours", usual.Hours, 4)
	near(t, "cost", usual.Cost, 4)
	near(t, "for jobs", usual.Used, 1)
	near(t, "each", usual.Each(), 2)
	near(t, "unused", usual.Unused(), 0.75)
	q := history.Query{From: now.Add(-24 * time.Hour), To: now, Step: time.Hour, By: history.ByJob, Cloud: "google"}
	if r := report(t, p, q); len(r.VMs) != 1 || r.VMs[0] != usual || !r.GoneSince.Equal(since) || r.VMCost != usual.Cost {
		t.Errorf("a report about one cloud: %+v", r.VMs)
	}
	if q.Repository = "example/app"; len(report(t, p, q).VMs) != 0 {
		t.Error("a report about a part of the jobs has VMs")
	}
	if all, _, err := p.Machines(t.Context(), now.Add(-10*time.Minute), now); err != nil || len(all) != 0 {
		t.Errorf("the first answer about a taken VM stays: %+v, %v", all, err)
	}
	if err := p.Forget(t.Context(), now.Add(-90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if all, _, err := p.Machines(t.Context(), now.Add(-24*time.Hour), now); err != nil || len(all) != 2 || all[1].Refused != 0 {
		t.Errorf("after they were forgotten: %+v, %v", all, err)
	}
}
