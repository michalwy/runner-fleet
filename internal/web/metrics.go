package web

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// metrics serves the text format of Prometheus. Everything comes from one copy of the state, so the numbers fit together.
func (s *Server) metrics(w http.ResponseWriter, _ *http.Request) {
	f := s.fleet()
	var b exposition
	b.metric("runner_fleet_active", "gauge", "Whether this controller has the session with GitHub, knows the VMs of one cloud at least, and decides.")
	b.value(number(f.Active))

	b.metric("runner_fleet_dry_run", "gauge", "Whether the VMs and the runners are only imagined.")
	b.value(number(f.DryRun))

	b.metric("runner_fleet_jobs", "gauge", "Jobs that GitHub has assigned, by state. Missing: the runner is gone and GitHub has not noticed.")
	for _, q := range f.Queues {
		b.value(float64(q.Waiting), "repository", q.Repository, "profile", q.Profile, "state", "waiting")
		b.value(float64(q.Running), "repository", q.Repository, "profile", q.Profile, "state", "running")
		b.value(float64(q.Missing), "repository", q.Repository, "profile", q.Profile, "state", "missing")
	}
	b.metric("runner_fleet_jobs_finished_total", "counter", "Jobs that ended, by the result that GitHub reports.")
	for _, q := range f.Queues {
		for _, result := range status.AllResults(q.Totals.Finished) { // from 0, or increase() misses the first one
			b.value(float64(q.Totals.Finished[result]), "repository", q.Repository, "profile", q.Profile, "result", result)
		}
	}
	b.metric("runner_fleet_jobs_lost_total", "counter", "Jobs that ended because their VM was gone.")
	for _, q := range f.Queues {
		b.value(float64(q.Totals.Lost), "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_jobs_repeated_total", "counter", "Lost jobs that were started again.")
	for _, q := range f.Queues {
		b.value(float64(q.Totals.Repeated), "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_jobs_given_up_total", "counter", "Jobs that were lost more often than max_retries allows.")
	for _, q := range f.Queues {
		b.value(float64(q.Totals.GivenUp), "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_job_wait_seconds", "histogram", "Time from the queue at GitHub until a runner had the job.")
	for _, q := range f.Queues {
		b.histogram(q.Totals.Waits, "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_job_run_seconds", "histogram", "Time from then until the job ended.")
	for _, q := range f.Queues {
		b.histogram(q.Totals.Runs, "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_job_wait_recent_max_seconds", "gauge", "The longest wait of the jobs that got a runner in the last 10 minutes.")
	b.value(f.LongestWait.Seconds())
	b.metric("runner_fleet_paused", "gauge", "Whether nothing starts for a repository because it is public.")
	for _, q := range f.Queues {
		b.value(number(q.Paused), "repository", q.Repository, "profile", q.Profile)
	}

	b.metric("runner_fleet_vms", "gauge", "VMs that exist or are being created, by state.")
	for _, p := range f.Profiles {
		for _, variant := range p.Variants {
			for _, state := range status.States {
				n := 0
				for _, v := range f.VMs {
					if v.Profile == p.Name && v.Variant == variant.Name && v.State == state {
						n++
					}
				}
				b.value(float64(n), "profile", p.Name, "variant", variant.Name, "state", state)
			}
		}
	}
	b.metric("runner_fleet_variant_active", "gauge", "Whether new VMs of the profile are of this variant.")
	for _, p := range f.Profiles {
		for _, variant := range p.Variants {
			b.value(number(variant.Name == p.Active), "profile", p.Name, "variant", variant.Name)
		}
	}
	b.metric("runner_fleet_variant_vm_hours", "gauge", "The part of a variant in the VM hours of the last 24 hours.")
	for _, p := range f.Profiles {
		for _, variant := range p.Variants {
			b.value(variant.VMHours, "profile", p.Name, "variant", variant.Name)
		}
	}
	b.metric("runner_fleet_price_usd_per_hour", "gauge", "What a kind of VM costs in an hour, as far as it is known, with what the configuration adds.")
	type kind struct{ cloud, machine, zone, spot string }
	seen := map[kind]bool{}
	for _, p := range f.Profiles {
		for _, variant := range p.Variants {
			for _, c := range variant.Candidates {
				k := kind{c.Cloud, c.Type, c.Zone, strconv.FormatBool(c.Spot)}
				if c.Price == 0 || seen[k] {
					continue
				}
				seen[k] = true
				b.value(c.Price, "cloud", k.cloud, "type", k.machine, "zone", k.zone, "spot", k.spot)
			}
		}
	}
	b.metric("runner_fleet_vm_price_usd_per_hour", "gauge", "What a VM that exists costs in an hour, if that is known.")
	for _, v := range f.VMs {
		if v.PriceNow > 0 {
			b.value(v.PriceNow, "vm", v.Name, "cloud", v.Cloud, "slots", strconv.Itoa(v.Slots))
		}
	}
	b.metric("runner_fleet_cost_usd_total", "counter", "Estimated cost of the VMs whose price is known.")
	for _, c := range f.Clouds {
		b.value(c.Cost, "cloud", c.Name)
	}
	b.metric("runner_fleet_jobs_cost_usd_total", "counter", "The part of it for slots with a job.")
	for _, q := range f.Queues {
		b.value(q.Totals.Cost, "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_vm_hours_unpriced", "gauge", "VM hours of the last 24 hours whose price is not known.")
	b.value(f.Costs.Sum().Unpriced)
	b.metric("runner_fleet_vms_limit", "gauge", "The setting max_vms.")
	b.value(float64(f.MaxVMs))
	b.metric("runner_fleet_vm_hours", "gauge", "VM hours of the last 24 hours, as far as they are known.")
	b.value(f.VMHours)
	b.metric("runner_fleet_vm_hours_assumed", "gauge", "Hours that count for the limit too, for a time before the start of which nothing is known.")
	b.value(f.AssumedHours)
	b.metric("runner_fleet_vm_hours_limit", "gauge", "The setting max_vm_hours_per_day.")
	b.value(f.MaxVMHours)
	b.metric("runner_fleet_slots", "gauge", "Slots of the VMs that are ready, by what they do.")
	for _, p := range f.Profiles {
		all, used := 0, 0
		for _, v := range f.VMs {
			if v.Profile == p.Name && v.State == status.Ready {
				if v.Drained == "" {
					all += v.Slots
				} else {
					all += v.Busy() // its free slots are of no use
				}
				used += v.Busy()
			}
		}
		b.value(float64(used), "profile", p.Name, "state", "busy")
		b.value(float64(max(0, all-used)), "profile", p.Name, "state", "free")
	}

	b.metric("runner_fleet_github_answered_timestamp_seconds", "gauge", "When GitHub last answered. It does so at least every minute.")
	for _, q := range f.Queues {
		b.value(seconds(q.Answered), "repository", q.Repository, "profile", q.Profile)
	}
	b.metric("runner_fleet_cloud_answered_timestamp_seconds", "gauge", "When the cloud last listed the VMs. It is asked every 30 seconds.")
	if len(f.Clouds) < 2 { // as it was before there could be several
		b.value(seconds(f.CloudAnswered))
	} else {
		for _, c := range f.Clouds {
			b.value(seconds(c.Answered), "cloud", c.Name)
		}
	}
	b.metric("runner_fleet_errors_total", "counter", "Errors in the log, by message.")
	errors := s.log.Errors()
	for _, kind := range slices.Sorted(maps.Keys(errors)) {
		b.value(float64(errors[kind]), "kind", kind)
	}
	if f.Elsewhere != nil {
		b.calls(f.Elsewhere.Calls)
		b.metric("runner_fleet_github_fleet_calls_left", "gauge", "How many calls GitHub still allows the App of the fleet in this hour.")
		for _, l := range f.Elsewhere.Left {
			b.value(float64(l.Calls), "owner", l.Owner)
		}
	}
	if f.Route != nil {
		b.route(f.Route)
	}
	if s.Speed != nil {
		b.speed(s.Speed())
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write(b.Bytes())
}

// calls writes what it takes to look at the jobs outside the fleet. The jobs themselves are in no metric.
func (b *exposition) calls(all []status.Calls) {
	b.metric("runner_fleet_elsewhere_calls_total", "counter", "Calls to GitHub about the jobs outside the fleet. GitHub should not count those whose answer is the same as before.")
	for _, c := range all {
		b.value(float64(c.Changed), "repository", c.Repository, "answer", "changed")
		b.value(float64(c.Same), "repository", c.Repository, "answer", "same")
	}
	b.metric("runner_fleet_github_calls_left", "gauge", "How many calls GitHub still allowed the App in this hour, when it was last asked about the jobs outside the fleet.")
	for _, c := range all {
		if !c.Until.IsZero() {
			b.value(float64(c.Left), "repository", c.Repository)
		}
	}
}

// route writes how much the places have that jobs are sent to.
func (b *exposition) route(r *status.Route) {
	labels := func(p status.RoutePlace) []string {
		return []string{"place", p.Name, "fleet", strconv.FormatBool(p.Fleet)}
	}
	b.metric("runner_fleet_route_jobs_sent_total", "counter", "Jobs of workflows that asked where to run, by the place that they were sent to.")
	for _, p := range r.Places {
		b.value(float64(p.Sent), labels(p)...)
	}
	b.metric("runner_fleet_route_failed_answers_total", "counter", "Workflows that asked in a way that has no answer.")
	b.value(float64(r.Failed))
	limit := func(name, help string, limited func(status.RoutePlace) bool, of func(status.RoutePlace) float64) {
		b.metric(name, "gauge", help)
		for _, p := range r.Places {
			if limited(p) {
				b.value(of(p), labels(p)...)
			}
		}
	}
	jobs := func(p status.RoutePlace) bool { return p.MaxJobs > 0 }
	minutes := func(p status.RoutePlace) bool { return p.MaxMinutes > 0 }
	limit("runner_fleet_route_jobs", "Jobs that a place with max_jobs has now.", jobs, func(p status.RoutePlace) float64 { return float64(p.Jobs) })
	limit("runner_fleet_route_jobs_limit", "The setting max_jobs.", jobs, func(p status.RoutePlace) float64 { return float64(p.MaxJobs) })
	limit("runner_fleet_route_minutes", "Minutes that a place with max_minutes_per_month has had since the beginning of the month in UTC, as the place counts them.", minutes, func(p status.RoutePlace) float64 { return p.Minutes })
	limit("runner_fleet_route_minutes_limit", "The setting max_minutes_per_month.", minutes, func(p status.RoutePlace) float64 { return p.MaxMinutes })
	limit("runner_fleet_route_limit_unknown", "Whether a limit cannot be checked now, so that no job is sent there.", func(p status.RoutePlace) bool { return p.Limited },
		func(p status.RoutePlace) float64 { return number(p.Unknown != "") })
}

// speed writes how fast the machines have been, if that is known.
func (b *exposition) speed(s *history.Speed) {
	if s == nil {
		return
	}
	b.metric("runner_fleet_speed_measured_timestamp_seconds", "gauge", "When the numbers about the last 28 days were calculated from the history. It happens every hour.")
	b.value(seconds(s.At))
	b.metric("runner_fleet_recent_job_run_seconds", "gauge", "The middle run time of a job on a kind of machine in the last 28 days, if it succeeded.")
	for _, j := range s.Jobs {
		b.value(j.Ran, "repository", j.Repository, "workflow", j.Workflow, "job", j.Name, "cloud", j.Cloud, "type", j.Machine)
	}
	b.metric("runner_fleet_recent_job_runs", "gauge", "How many runs that rests on.")
	for _, j := range s.Jobs {
		b.value(float64(j.Runs), "repository", j.Repository, "workflow", j.Workflow, "job", j.Name, "cloud", j.Cloud, "type", j.Machine)
	}
	b.usage(s.Usage)
	machines := func(name, help string, of func(history.MachineSpeed) float64, unknown bool) {
		b.metric(name, "gauge", help)
		for _, m := range s.Machines {
			if v := of(m); v > 0 || unknown {
				b.value(v, "cloud", m.Cloud, "type", m.Machine)
			}
		}
	}
	machines("runner_fleet_machine_job_time", "The setting job_time of a kind of machine.", func(m history.MachineSpeed) float64 { return m.JobTime }, false)
	machines("runner_fleet_machine_job_time_measured", "The same as the jobs of the last 28 days show it. The machine with most jobs is right by definition.",
		func(m history.MachineSpeed) float64 { return m.Measured }, false)
	machines("runner_fleet_machine_job_time_runs", "How many runs that rests on.", func(m history.MachineSpeed) float64 { return float64(m.Runs) }, true)
	machines("runner_fleet_machine_slots_used_ratio", "The part of the slots that had a job while jobs ran.", func(m history.MachineSpeed) float64 { return m.Busy }, false)
}

// exposition writes the text format. It is small enough to need no library.
type exposition struct {
	bytes.Buffer
	name string
}

func (b *exposition) metric(name, kind, help string) {
	b.name = name
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
}

var escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// value writes one line. The labels are pairs of a name and a value.
func (b *exposition) value(v float64, labels ...string) { b.line("", v, labels...) }

func (b *exposition) line(suffix string, v float64, labels ...string) {
	b.WriteString(b.name + suffix)
	for i := 0; i < len(labels); i += 2 {
		open := ","
		if i == 0 {
			open = "{"
		}
		fmt.Fprintf(b, `%s%s="%s"`, open, labels[i], escape.Replace(labels[i+1]))
	}
	if len(labels) > 0 {
		b.WriteString("}")
	}
	fmt.Fprintf(b, " %s\n", strconv.FormatFloat(v, 'f', -1, 64))
}

func (b *exposition) histogram(h status.Waits, labels ...string) {
	sum := 0
	for i, n := range h.Counts {
		sum += n
		limit := "+Inf"
		if i < len(status.WaitLimits) {
			limit = strconv.FormatFloat(status.WaitLimits[i], 'f', -1, 64)
		}
		b.line("_bucket", float64(sum), append(slices.Clone(labels), "le", limit)...)
	}
	b.line("_sum", h.Sum, labels...)
	b.line("_count", float64(sum), labels...)
}

func number(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// seconds is 0 for a time that never was, so that an alert on its age fires.
func seconds(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixMilli()) / 1000
}
