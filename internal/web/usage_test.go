package web_test

import (
	"os"
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

// job is what one used in 200 seconds.
var job = status.Usage{CPU: 480, CPUWait: 12, Memory: 3 << 30, Processes: 2 << 30, Files: 1536 << 20, WithCache: 5 << 30, Written: 700 << 20}

func TestUsageOfJobs(t *testing.T) {
	f, log := full()
	h := web.New(func() status.Fleet { return f }, log, "test")
	if _, page := get(t, h, "/jobs"); strings.Contains(page, "CPUs") {
		t.Error("columns for something that is not known of any job")
	}
	f.Ended[0].Usage, f.Ended[0].Ran = job, 200e9
	f.Ended[1].Usage, f.Ended[1].Ran = status.Usage{CPU: 1, WithCache: 1 << 30}, 200e9 // the agent began in the middle of the job
	_, page := get(t, h, "/jobs")
	for _, want := range []string{
		`<td class="n used" title="8m00s of processor time. Something in the job waited for a processor for 12s">2.4</td>`,
		`<td class="n used" title="Processes 2.0 GB, files in memory 1.5 GB, each at its highest. With copies of files on the disk 5.0 GB. Written to the disk: 700 MB">3.0 GB</td>`,
		`<td class="n used" title="1s of processor time">0.1</td><td class="n used" title="Only known with copies of files on the disk. With copies of files on the disk 1.0 GB">–</td>`,
		`<td class="n used" title="Not known">–</td><td class="n used" title="Not known">–</td>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/jobs-used.html", []byte(page), 0o600)
	}
	_, last := get(t, h, "/")
	if !strings.Contains(last, `<td class="n used" title="8m00s of processor time. Something in the job waited for a processor for 12s">2.4</td>`) {
		t.Error("the list on the page about now lacks what a job used")
	}
	for i := range f.Ended {
		f.Ended[i].Usage = status.Usage{}
	}
	f.Ended[len(f.Ended)-1].Usage = job
	if _, page := get(t, h, "/"); !strings.Contains(page, "CPUs") {
		t.Error("the columns go away when only an older job has them")
	}
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		for i := range f.Ended {
			f.Ended[i].Usage = status.Usage{CPU: float64(37*i%900) + 1, Memory: int64(i%14)<<30 + 700<<20, Processes: 1 << 29}
		}
		_, page := get(t, h, "/")
		_ = os.WriteFile(dir+"/now-used.html", []byte(page), 0o600)
	}
}

func TestStatisticsOfUsage(t *testing.T) {
	if _, page := get(t, withPast(&past{}), "/statistics"); strings.Contains(page, "CPUs") {
		t.Error("columns for something that is not known of any job")
	}
	h := withPast(&past{used: true})
	_, all := get(t, h, "/statistics?sort=memory")
	_, one := get(t, h, "/statistics?job=example/app|CI|test")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/statistics-used.html", []byte(all), 0o600)
		_ = os.WriteFile(dir+"/statistics-used-job.html", []byte(one), 0o600)
	}
	if !strings.Contains(all, `<td class="n">0.8</td>`) || !strings.Contains(all, `<td class="n">1.3 GB</td>`) || !strings.Contains(all, ">2.4</td>") {
		t.Error("the jobs lack what they used")
	}
	if a, b := strings.Index(all, ">deploy</a>"), strings.Index(all, ">test</a>"); a < 0 || b < a {
		t.Error("the job with most memory should be the first one")
	}
	if !strings.Contains(one, "<h2>CPUs, middle</h2><p>1.5</p><small>highest 5 %: 3.4</small>") || !strings.Contains(one, "<h2>Memory, middle</h2><p>2.2 GB</p><small>highest 5 %: 5.1 GB</small>") {
		t.Error("the page of a job lacks what it used")
	}
	if _, page := get(t, h, "/statistics?by=repository"); strings.Contains(page, ">CPUs") && strings.Contains(page, "sort=cpus") {
		t.Error("what different jobs used does not belong together")
	}
}

func TestUsageMetrics(t *testing.T) {
	h := withPast(&past{})
	id := history.JobID{Repository: "example/app", Workflow: "CI", Name: "test"}
	h.Speed = func() *history.Speed {
		return &history.Speed{At: now, Usage: []history.JobUsage{
			{JobID: id, Runs: 12, Middle: status.Usage{CPU: 300, Memory: 1000, Processes: 1000}, High: status.Usage{CPU: 480.5, Memory: 3000, Processes: 3000}},
		}}
	}
	_, all := get(t, h, "/metrics")
	const of = `{repository="example/app",workflow="CI",job="test"`
	for _, want := range []string{
		`runner_fleet_recent_job_cpu_seconds` + of + `,quantile="0.5"} 300`, `runner_fleet_recent_job_cpu_seconds` + of + `,quantile="0.95"} 480.5`,
		`runner_fleet_recent_job_memory_bytes` + of + `,kind="needed",quantile="0.95"} 3000`, `runner_fleet_recent_job_memory_bytes` + of + `,kind="files",quantile="0.5"} 0`,
		`runner_fleet_recent_job_usage_runs` + of + `} 12`,
	} {
		if !strings.Contains(all, want+"\n") {
			t.Errorf("the metrics lack %s", want)
		}
	}
	for _, not := range []string{"cpu_wait_seconds{", `kind="with_cache"`, "written_bytes{"} {
		if strings.Contains(all, not) {
			t.Errorf("%s is not known, but it is there", not)
		}
	}
}
