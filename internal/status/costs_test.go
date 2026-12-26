package status

import (
	"math"
	"testing"
	"time"
)

func TestCostsOf(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 30, 0, time.UTC)
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	vms := []Lifetime{
		{VMPrice{"a", 0.4, 4}, "google", ago(3), ago(1)},
		{VMPrice{"b", 0.2, 1}, "aws", ago(30), ago(23)}, // one hour of it counts
		{VMPrice{"c", 0, 2}, "aws", ago(2), now},
		{VMPrice{"d", 0.4, 4}, "google", ago(40), ago(25)},
	}
	jobs := []Work{
		{"a", 0, ago(2.5), ago(1.5)}, {"a", 1, ago(2), ago(0.5)}, // the second one ends with its VM
		{"b", 1, ago(30), ago(23.5)}, {"c", 0, ago(2), ago(1)}, {"gone", 0, ago(2), ago(1)},
	}
	near := func(what string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: %g, want %g", what, got, want)
		}
	}
	costs, queues := CostsOf(now, time.Time{}, vms, jobs)
	if len(costs.Clouds) != 2 || costs.Clouds[0].Cloud != "google" || len(costs.Points) != 24*60+1 {
		t.Fatalf("%d points, clouds %+v", len(costs.Points), costs.Clouds)
	}
	g, a := costs.Clouds[0], costs.Clouds[1]
	near("google", g.USD, 0.8)
	near("its jobs", g.Jobs, 0.2)
	near("idle", g.Idle, 0.2) // for half an hour
	near("empty", g.Empty, 0.4)
	near("unused", g.Unused(), 0.75)
	near("aws", a.USD, 0.2)
	near("its jobs", a.Jobs, 0.1)
	near("without a price", a.Unpriced, 2)
	near("the first queue", queues[0], 0.1)
	near("the second queue", queues[1], 0.2)
	sum := CostPoint{}
	for _, p := range costs.Points {
		sum.Join(p)
	}
	near("all points", sum.USD, 1)
	near("the unused part", sum.Unused, 0.7)
	if last := costs.Points[len(costs.Points)-1]; !last.Unpriced || last.Length != 30*time.Second || last.USD != 0 {
		t.Errorf("the last point: %+v", last)
	}

	// Before the time of which the VMs are known, nothing is drawn.
	if costs, _ := CostsOf(now, ago(2), vms, jobs); len(costs.Points) != 121 || !costs.Points[0].Start.Equal(ago(2).Truncate(Step)) {
		t.Errorf("%d points since two hours", len(costs.Points))
	}
	if costs, _ := CostsOf(now, now, nil, nil); costs.Sum() != (CloudCost{}) || costs.Sum().Unused() != 0 {
		t.Errorf("nothing costs %+v", costs)
	}
}
