package web_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// withCosts invents prices for the VMs of a full fleet and of the jobs that ended, some of them in a second cloud.
func withCosts(f status.Fleet) status.Fleet {
	lives := map[string]*status.Lifetime{}
	var jobs []status.Work
	add := func(cloud, repository, runner string, from, until time.Time) float64 {
		name := runner[:strings.LastIndex(runner, "-")]
		v := lives[name]
		if v == nil {
			v = &status.Lifetime{VMPrice: status.VMPrice{VM: name, USD: 0.12, Slots: 4}, Cloud: cloud, From: from, Until: until}
			lives[name] = v
		}
		if from = from.Add(-90 * time.Second); from.Before(v.From) {
			v.From = from
		}
		if last := until.Add(5 * time.Minute); last.After(v.Until) {
			v.Until = last
		}
		queue := 0
		for i, q := range f.Queues {
			if q.Repository == repository {
				queue = i
			}
		}
		jobs = append(jobs, status.Work{VM: name, Queue: queue, From: from, Until: until})
		return until.Sub(from).Hours() * v.PerSlot()
	}
	f.Ended = append([]status.Job(nil), f.Ended...)
	for i := range f.Ended {
		j := &f.Ended[i]
		if i/4%5 == 3 {
			j.Cloud = "aws"
		}
		if j.Ran > 0 {
			j.Cost = add(j.Cloud, j.Repository, j.Runner, j.Ended.Add(-j.Ran), j.Ended)
		}
	}
	f.Current = append([]status.Current(nil), f.Current...)
	for i := range f.Current {
		if j := &f.Current[i]; j.Runner != "" {
			j.Cost = add(j.Cloud, j.Repository, j.Runner, j.Started, f.Now)
		}
	}
	var vms []status.Lifetime
	for _, v := range lives {
		vms = append(vms, *v)
	}
	f.VMs = append([]status.VM(nil), f.VMs...)
	for i := range f.VMs {
		v := &f.VMs[i]
		v.Cost = 0.12 * f.Now.Sub(v.Created).Hours()
		if i != 1 { // of this one not all jobs are known
			unused := v.Cost * float64(10+i*7) / 100
			v.Unused = &unused
		}
	}
	var parts map[int]float64
	f.Costs, parts = status.CostsOf(f.Now, time.Time{}, vms, jobs)
	f.Queues = append([]status.Queue(nil), f.Queues...)
	for i := range f.Queues {
		f.Queues[i].Cost = parts[i]
		var own []status.Job
		for _, j := range f.Ended {
			if j.Repository == f.Queues[i].Repository {
				own = append(own, j)
			}
		}
		f.Queues[i].Day = status.CountJobs(own)
	}
	return f
}

func TestCostsOnPage(t *testing.T) {
	plain, _ := full()
	f := withCosts(plain)
	h := newServer(func() status.Fleet { return f })
	_, page := get(t, h, "/")
	_, history := get(t, h, "/history")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/costs.html", []byte(page), 0o600)
		_ = os.WriteFile(dir+"/costs-history.html", []byte(history), 0o600)
	}
	sum := f.Costs.Sum()
	for _, want := range []string{
		"<h2>Cost in 24 hours, estimated</h2>", fmt.Sprintf("<p>$%.2f <small>%.0f %% unused</small></p>", sum.USD, 100*sum.Unused()),
		"Google Cloud</td>", "AWS</td>", `<tr class="sum"><td>All</td>`, "<h3>Cost, USD per hour</h3>", "of it for slots without a job: $",
		"$0.38 so far<span class=\"quiet\">, 10 % unused</span>", "$0.33 so far<span class=\"quiet\"></span>", "Job estimate: $0.1012/h",
		"Not the bill: VM time at the known prices",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, "NaN") || strings.Contains(page, "ZgotmplZ") || strings.Contains(page, "Incomplete") || strings.Count(page, "<figure>") != 6 {
		t.Error("a wrong number, a gap or a missing chart")
	}
	if !strings.Contains(history, "Unused part of it") || strings.Contains(history, "NaN") {
		t.Error("the table of the history lacks the costs")
	}

	// What is not known is named.
	f.Costs.Clouds[1].Unpriced = 3.21
	f.EndedFrom, f.EndedProblem = now.Add(-time.Hour), "GitHub is being asked for the earlier ones"
	if _, page := get(t, h, "/"); !strings.Contains(page, "Without 3.2 VM hours whose price is not known. Not all jobs are known yet") || !strings.Contains(page, `title="Incomplete. Without 3.2`) {
		t.Error("the page does not say what is missing in the costs")
	}

	// Without any price the page is as it was.
	f = plain
	f.Profiles = slices.Clone(f.Profiles)
	f.Profiles[0].Variants = f.Profiles[0].Variants[:1]
	f.Costs, _ = status.CostsOf(now, time.Time{}, []status.Lifetime{{VMPrice: status.VMPrice{VM: "a", Slots: 1}, From: now.Add(-time.Hour), Until: now}}, nil)
	for _, path := range []string{"/", "/jobs", "/history"} {
		if _, page := get(t, h, path); strings.Contains(strings.ToLower(page), "estimated") || strings.Contains(page, ">Cost<") {
			t.Errorf("%s speaks of costs although no price is known", path)
		}
	}
}

func TestCostMetrics(t *testing.T) {
	f, _ := full()
	f.VMs[1].PriceNow = 0.12
	f.Clouds = []status.Cloud{{Name: "google", Cost: 1.5}}
	f.Queues[0].Totals.Cost = 0.7
	f.Costs.Clouds = []status.CloudCost{{Cloud: "google", Unpriced: 2}}
	_, text := get(t, newServer(func() status.Fleet { return f }), "/metrics")
	for _, want := range []string{
		fmt.Sprintf("runner_fleet_vm_price_usd_per_hour{vm=%q,cloud=\"google\",slots=\"4\"} 0.12\n", f.VMs[1].Name),
		"runner_fleet_cost_usd_total{cloud=\"google\"} 1.5\n",
		"runner_fleet_jobs_cost_usd_total{repository=\"example/app\",profile=\"fleet\"} 0.7\n",
		"runner_fleet_vm_hours_unpriced 2\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the metrics lack %q", want)
		}
	}
	if strings.Count(text, "runner_fleet_vm_price_usd_per_hour{") != 1 {
		t.Error("a price of a VM that has none")
	}
}
