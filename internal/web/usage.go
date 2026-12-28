package web

import (
	"fmt"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// amount writes bytes as people read them. Zero is not known.
func amount(bytes float64) string {
	switch {
	case bytes <= 0:
		return "–"
	case bytes < 1<<20:
		return "<1 MB"
	case bytes < 1000<<20:
		return fmt.Sprintf("%.0f MB", bytes/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", bytes/(1<<30))
}

// processors writes how many were busy on average. Zero is not known.
func processors(n float64) string {
	if n <= 0 {
		return "–"
	}
	return fmt.Sprintf("%.1f", max(n, 0.1))
}

func secondsOf(s float64) string { return took(time.Duration(s * float64(time.Second))) }

// usage is what a job used, for the lists.
type usage struct{ CPU, CPUHelp, Memory, MemoryHelp string }

func usageOf(j status.Job) usage {
	u := usage{CPU: processors(j.CPUs()), CPUHelp: "Not known", Memory: amount(float64(j.Usage.Memory)), MemoryHelp: "Not known"}
	if j.Usage.CPU > 0 {
		u.CPUHelp = secondsOf(j.Usage.CPU) + " of processor time"
		if wait := j.Usage.CPUWait; wait > 0 {
			u.CPUHelp += ". Something in the job waited for a processor for " + secondsOf(max(wait, 1))
		}
	}
	if m := j.Usage; m.Processes > 0 {
		files := "none"
		if m.Files > 0 {
			files = amount(float64(m.Files))
		}
		u.MemoryHelp = "Processes " + amount(float64(m.Processes)) + ", files in memory " + files + ", each at its highest"
	}
	if m := j.Usage.WithCache; m > 0 {
		if j.Usage.Processes == 0 {
			u.MemoryHelp = "Only known with copies of files on the disk"
		}
		u.MemoryHelp += ". With copies of files on the disk " + amount(float64(m))
	}
	if n := j.Usage.Written; n > 0 {
		u.MemoryHelp += ". Written to the disk: " + amount(float64(n))
	}
	return u
}

// anyUsage tells whether the lists need columns for it.
func anyUsage(jobs []status.Job) bool {
	return slices.ContainsFunc(jobs, func(j status.Job) bool { return j.Usage != status.Usage{} })
}

// usage writes what the jobs that run often used.
func (b *exposition) usage(all []history.JobUsage) {
	if len(all) == 0 {
		return
	}
	job := func(u history.JobUsage) []string {
		return []string{"repository", u.Repository, "workflow", u.Workflow, "job", u.Name}
	}
	write := func(name, help string, of func(status.Usage) float64, known func(history.JobUsage) bool, more ...string) {
		if name != "" {
			b.metric(name, "gauge", help)
		}
		for _, u := range all {
			if known(u) {
				b.value(of(u.Middle), append(append(job(u), more...), "quantile", "0.5")...)
				b.value(of(u.High), append(append(job(u), more...), "quantile", "0.95")...)
			}
		}
	}
	some := func(of func(status.Usage) float64) func(history.JobUsage) bool {
		return func(u history.JobUsage) bool { return of(u.High) > 0 }
	}
	cpu, wait := func(u status.Usage) float64 { return u.CPU }, func(u status.Usage) float64 { return u.CPUWait }
	write("runner_fleet_recent_job_cpu_seconds", "Processor time of a job in the last 28 days, if it succeeded: the middle value, and what one of twenty runs exceeds.", cpu, some(cpu))
	write("runner_fleet_recent_job_cpu_wait_seconds", "The same for the time in which something in the job waited for a processor.", wait, some(wait))
	b.metric("runner_fleet_recent_job_memory_bytes", "gauge", "The same for the highest use of memory. needed: processes and files in memory together. with_cache: also with copies of files on the disk.")
	needed := func(u status.Usage) float64 { return float64(u.Memory) }
	cached := func(u status.Usage) float64 { return float64(u.WithCache) }
	write("", "", needed, some(needed), "kind", "needed")
	write("", "", func(u status.Usage) float64 { return float64(u.Processes) }, some(needed), "kind", "processes")
	write("", "", func(u status.Usage) float64 { return float64(u.Files) }, some(needed), "kind", "files")
	write("", "", cached, some(cached), "kind", "with_cache")
	written := func(u status.Usage) float64 { return float64(u.Written) }
	write("runner_fleet_recent_job_disk_written_bytes", "The same for what the job wrote to the disk of the VM.", written, some(written))
	b.metric("runner_fleet_recent_job_usage_runs", "gauge", "How many runs these numbers rest on.")
	for _, u := range all {
		b.value(float64(u.Runs), job(u)...)
	}
}
