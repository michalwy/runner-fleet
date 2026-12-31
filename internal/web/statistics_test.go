package web_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

// past is a pretended database. It answers every question with the same jobs.
type past struct {
	hours []history.Hour
	asked history.Query
	mixed bool // some jobs are elsewhere
	err   error
	empty bool
	first time.Time // the first VM
	used  bool      // it is known what jobs used
	from  time.Time // of the last question about the money
}

func (p *past) Report(_ context.Context, q history.Query) (*history.Report, error) {
	p.asked = q
	if p.err != nil || p.empty {
		return &history.Report{}, p.err
	}
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // only pretended jobs
	r := &history.Report{Since: now.AddDate(0, 0, -20), Change: 1.12, VMCost: 21, Unpriced: 3, Repositories: []string{"example/app", "example/shop"},
		Clouds: []string{"aws", "google", "verda"}, MachineTypes: []string{"CPU-TURIN.8V.32G", "c4d-standard-8", "m8g.2xlarge", "n4d-standard-8"}}
	for i := range int((q.To.Sub(q.From) + q.Step - 1) / q.Step) {
		n := 20 + random.IntN(40)
		failed := random.IntN(6)
		if i%7 == 5 {
			continue // nobody works
		}
		ran := 240 + 20*random.Float64() + 2*float64(i)
		r.Steps = append(r.Steps, history.Step{Start: q.From.Add(time.Duration(i) * q.Step), Numbers: history.Numbers{Jobs: n, Succeeded: n - failed, Failed: failed,
			Waited: 45 + 20*random.Float64(), LongWait: 90 + 60*random.Float64(), Ran: ran, LongRun: 2.4 * ran, Cost: 0.012 * float64(n), Priced: n}})
	}
	r.Now = history.Numbers{Jobs: 1042, Succeeded: 980, Failed: 47, Lost: 6, Waited: 52, LongWait: 118, Ran: 262, LongRun: 640, Cost: 12.5, Priced: 1020, Free: 10}
	r.Before = history.Numbers{Jobs: 900, Succeeded: 860, Failed: 30, Lost: 2, Waited: 50, LongWait: 120, Ran: 240, LongRun: 610, Cost: 11.2, Priced: 900}
	for i, name := range []string{"test", "build <image>", "lint", "browser tests of the whole shop with every payment", "deploy"} {
		id := history.JobID{Repository: r.Repositories[i%2], Workflow: "CI", Name: name}
		r.Jobs = append(r.Jobs, id)
		n := 400 - 90*i
		g := history.Group{JobID: id, Change: []float64{1.31, 0.88, 1.01, 0, 1.06}[i], Numbers: history.Numbers{Jobs: n, Succeeded: n - 5*i, Failed: 5 * i, Lost: i % 3,
			Waited: 40 + 3*float64(i), Ran: 100 + 90*float64(i), LongRun: 190 + 140*float64(i), Cost: 1 + float64((i*3)%5), Priced: n}}
		if i != 2 && p.used {
			r.Now.WithUsage, g.WithUsage, g.CPUs, g.HighCPUs, g.Memory, g.HighMemory = 700, n-5*i, 0.8+0.7*float64(i), 3.1, float64(900<<20*(i+1)), float64(1300<<20*(i+1))
			r.Now.CPUs, r.Now.HighCPUs, r.Now.Memory, r.Now.HighMemory = 1.5, 3.4, 2.2*(1<<30), 5.1*(1<<30)
		}
		for j := range 30 {
			g.Trend = append(g.Trend, g.Ran*(1+0.3*math.Sin(float64(i+j)/4)))
		}
		r.Groups = append(r.Groups, g)
		r.Last = append(r.Last, history.Job{Machine: "n4d-standard-8", Cost: 0.013, Repository: id.Repository, Workflow: "CI", Name: name, Cloud: "google",
			Result: []string{"succeeded", "failed"}[i%2], Ended: now.Add(-time.Duration(i*i*20+2) * time.Minute), Waited: 40 * time.Second, Ran: 200 * time.Second, URL: fmt.Sprintf("https://github.com/example/app/actions/runs/%d", i)})
	}
	if p.used {
		r.Last[0].Usage = job
	}
	for i, m := range r.MachineTypes {
		r.Machines = append(r.Machines, history.Group{Machine: m, Cloud: []string{"verda", "google", "aws", "google"}[i], JobTime: 1 + 0.1*float64(i), Measured: 1 + 0.15*float64(i), Change: 1,
			Numbers: history.Numbers{Jobs: 100 + i, Succeeded: 100, Failed: i, Waited: 40, Ran: 200 + 40*float64(i), LongRun: 420 + 60*float64(i), Cost: 1.2, Priced: 100}})
	}
	if p.mixed {
		r.Places = []string{"GitHub", "Ubicloud"}
		r.Now.Elsewhere, r.Now.ElsewhereCost, r.Now.FleetWaited, r.Now.Included, r.Now.Saved = 312, 2.5, 61, 40, 0.42
		for i := range r.Steps {
			r.Steps[i].Elsewhere, r.Steps[i].ElsewhereCost = r.Steps[i].Jobs/4, r.Steps[i].Cost/5
		}
		for i := range r.Groups {
			r.Groups[i].Spots = [][]history.Spot{{{Cloud: "aws"}, {Cloud: "google"}, {Place: "Ubicloud"}}, {{Cloud: "google"}}, {{Place: "GitHub"}}}[i%3]
			if i%3 == 2 {
				r.Groups[i].Elsewhere = r.Groups[i].Jobs
			}
		}
		r.Last[2].Place, r.Last[2].Cloud, r.Last[2].Machine = "GitHub", "", "ubuntu-24.04"
		other := r.Machines[2]
		other.Cloud, other.Place, other.Machine, other.Elsewhere = "", "Ubicloud", "ubicloud-standard-4", other.Jobs
		r.Machines = append(r.Machines, other)
		if q.By == history.ByPlace {
			fleet, hosted := r.Machines[0], other
			fleet.Cloud, fleet.Machine, fleet.Spots = "", "", []history.Spot{{Cloud: "aws"}, {Cloud: "google"}}
			hosted.Place, hosted.Machine, other.Machine = "GitHub", "", ""
			r.Groups = []history.Group{fleet, hosted, other}
		}
	}
	switch {
	case q.Job != history.JobID{}:
		r.Slowest = r.Last
	case q.By == history.ByMachine:
		r.Groups, r.Machines = slices.Concat(r.Machines, []history.Group{{Numbers: history.Numbers{Jobs: 3}}}), nil
	case q.By == history.ByRepository:
		r.Groups[0].JobID, r.Groups[1].JobID, r.Groups = history.JobID{Repository: "example/app"}, history.JobID{Repository: "example/shop"}, r.Groups[:2]
	}
	if q.All() {
		r.VMs, r.GoneSince = kinds(), now.Add(-3*time.Hour)
	}
	return r, nil
}

// kinds are those of TestProfiles, and one that is not in the configuration any more.
func kinds() []history.VMs {
	of := func(variant, cloud, kind, zone string, spot bool, created, taken, refused int, hours float64, jobs int, cost, used float64) history.VMs {
		return history.VMs{Profile: "fleet", Variant: variant, Machine: status.Machine{Cloud: cloud, Type: kind, Zone: zone, Spot: spot}, Created: created, Taken: taken, Refused: refused,
			Hours: hours, Jobs: jobs, Cost: cost, Used: used}
	}
	return []history.VMs{
		of("cheap", "verda", "CPU-SAMPLE.8V.32G", "FIN-01", true, 21, 3, 6, 18.4, 212, 2.04, 1.5),
		of("cheap", "aws", "m7a.2xlarge", "eu-central-1a", false, 2, 0, 0, 1.2, 9, 0.46, 0.2),
		of("cheap", "google", "n2d-standard-8", "europe-southwest1-a", true, 0, 0, 14, 0, 0, 0, 0),
		of("cheap", "google", "c3-standard-8", "europe-west4-b", true, 1, 1, 0, 0.4, 2, 0.05, 0.04),
		of("fast", "aws", "m7a.2xlarge", "eu-central-1a", false, 4, 0, 0, 3.1, 33, 1.19, 0.9),
	}
}

func (p *past) Machines(context.Context, time.Time, time.Time) ([]history.VMs, time.Time, error) {
	if p.err != nil {
		return nil, time.Time{}, p.err
	}
	return kinds(), now.Add(-3 * time.Hour), nil
}

func (p *past) Spent(_ context.Context, from, _ time.Time) (sum history.VMs, first time.Time, err error) {
	if p.err != nil {
		return sum, first, p.err
	}
	for _, v := range kinds() {
		sum.Add(v)
	}
	p.from = from
	return sum, p.first, nil
}

func (p *past) Hourly(context.Context, time.Time, time.Time) ([]history.Hour, error) {
	return p.hours, p.err
}

func withPast(p *past) *web.Server {
	f, log := full()
	h := web.New(func() status.Fleet { return f }, log, "test")
	h.Past = p
	return h
}

func TestStatistics(t *testing.T) {
	p := &past{}
	h := withPast(p)
	job := url.QueryEscape("example/app|CI|test")
	for name, path := range map[string]string{
		"statistics": "/statistics", "repositories": "/statistics?by=repository", "machines": "/statistics?by=machine", "job": "/statistics?job=" + job, "day": "/statistics?last=24h", "year": "/statistics?last=1y",
		"month": "/statistics?last=month", "last-month": "/statistics?last=last-month", "last-week": "/statistics?last=last-week",
	} {
		code, page := get(t, h, path)
		if code != 200 || !strings.HasSuffix(strings.TrimSpace(page), "</html>") {
			t.Fatalf("%s: status %d: %s", path, code, page)
		}
		if strings.Contains(page, "NaN") || strings.Contains(page, "Inf") || strings.Contains(page, "ZgotmplZ") {
			t.Errorf("%s: a number or a link is broken", path)
		}
		if n := strings.Count(page, "<figure>"); n != 4 {
			t.Errorf("%s: %d charts", path, n)
		}
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/"+name+".html", []byte(page), 0o600)
		}
	}
	_, page := get(t, h, "/statistics")
	for _, want := range []string{
		"The history begins on 11 Nov 2026", "build &lt;image&gt;", "4.5 %", "▲ +12 %", "▲ +31 %", "▼ −12 %", "$12.50", "40 % of $21.00 in all", "Without the cost of 12 jobs, which is not known. Without 3 VMs", "4m22s",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	steps, values := regexp.MustCompile(`data-steps="([^"]*)"`).FindStringSubmatch(page), regexp.MustCompile(`data-values="([^"]*)"`).FindAllStringSubmatch(page, -1)
	if len(steps) != 2 || strings.Count(steps[1], "|") != 29 || !strings.HasPrefix(steps[1], "Mon 2 Nov|Tue 3 Nov|") || len(values) != 5 || strings.Count(values[0][1], "|") != 29 {
		t.Errorf("the script cannot say what the small lines show: %q, %q", steps, values)
	}
	if _, page := get(t, h, "/"); !strings.Contains(page, `<a href="statistics">Statistics</a>`) {
		t.Error("the first page has no link to the statistics")
	}
}

func TestStatisticsElsewhere(t *testing.T) {
	if _, page := get(t, withPast(&past{}), "/statistics"); strings.Contains(page, ">Where") || strings.Contains(page, "lsewhere") {
		t.Error("the page mentions places although nothing ran there")
	}
	p := &past{mixed: true}
	h := withPast(p)
	for path, want := range map[string][]string{
		"/statistics": {
			`<option value="fleet">Fleet</option><option value="GitHub">GitHub</option><option value="Ubicloud">Ubicloud</option>`, "312 elsewhere", "$2.50 elsewhere", "fleet: 1m01s",
			`<span class="key second">Elsewhere</span>`, `<h2>Saved, free minutes</h2><p>$0.42</p><small>40 jobs</small>`, "sort=saved", `aria-label="Ubicloud"`, `<use href="#github"/>`, "ubuntu-24.04", "52 % of the fleet", `<td class="n">–</td>`,
		},
		"/statistics?by=place":   {`<a href="statistics?where=fleet">Fleet</a>`, `<a href="statistics?where=Ubicloud">Ubicloud</a>`},
		"/statistics?by=machine": {`<a href="statistics?machine=ubicloud-standard-4&amp;where=Ubicloud">ubicloud-standard-4</a>`},
		"/statistics?where=Gone": {`<option value="Gone" selected>Gone</option>`},
		"/statistics?job=" + url.QueryEscape("example/app|CI|test"): {"The same job in each place", "ubicloud-standard-4"},
	} {
		code, page := get(t, h, path)
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/mixed"+map[bool]string{true: "-job", false: ""}[strings.Contains(path, "job=")]+map[bool]string{true: "-place", false: ""}[strings.Contains(path, "by=place")]+".html", []byte(page), 0o600)
		}
		for _, text := range want {
			if code != 200 || !strings.Contains(page, text) {
				t.Errorf("%s: status %d, the page lacks %q", path, code, text)
			}
		}
	}
	get(t, h, "/statistics?where=fleet")
	if p.asked.Where != history.Fleet {
		t.Errorf("asks for %q", p.asked.Where)
	}
}

func TestStatisticsQuery(t *testing.T) {
	p := &past{}
	h := withPast(p)
	today := now.UTC().Truncate(24 * time.Hour)
	for query, want := range map[string]history.Query{
		"":                             {From: today.AddDate(0, 0, -29), Step: 24 * time.Hour, By: history.ByJob},
		"last=7d":                      {From: today.AddDate(0, 0, -6), Step: 24 * time.Hour, By: history.ByJob},
		"last=24h":                     {From: now.UTC().Truncate(time.Hour).Add(-23 * time.Hour), Step: time.Hour, By: history.ByJob},
		"last=no&by=no&sort=no&job=no": {From: today.AddDate(0, 0, -29), Step: 24 * time.Hour, By: history.ByJob},
		"by=machine&cloud=aws&machine=m8g.2xlarge&result=lost":        {From: today.AddDate(0, 0, -29), Step: 24 * time.Hour, By: history.ByMachine, Cloud: "aws", Machine: "m8g.2xlarge", Result: "lost"},
		"by=machine&cloud=verda&machine=CPU-TURIN.8V.32G&result=lost": {From: today.AddDate(0, 0, -29), Step: 24 * time.Hour, By: history.ByMachine, Cloud: "verda", Machine: "CPU-TURIN.8V.32G", Result: "lost"},
		"job=example%2Fapp%7CCI%7Ca%7Cb":                              {From: today.AddDate(0, 0, -29), Step: 24 * time.Hour, By: history.ByJob, Job: history.JobID{Repository: "example/app", Workflow: "CI", Name: "a|b"}},
		// Another repository was chosen after the job.
		"job=example%2Fapp%7CCI%7Ca&repository=example/shop": {From: today.AddDate(0, 0, -29), Step: 24 * time.Hour, By: history.ByJob, Repository: "example/shop"},
	} {
		if code, _ := get(t, h, "/statistics?"+query); code != 200 {
			t.Errorf("%q: status %d", query, code)
		}
		want.To = now.UTC()
		if p.asked != want {
			t.Errorf("%q asks\n%+v, want\n%+v", query, p.asked, want)
		}
	}
}

func TestStatisticsCalendar(t *testing.T) {
	at := func(s string) time.Time {
		found, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, c := range []struct{ now, last, from, to, otherFrom, otherTo string }{
		{"2026-03-30T10:00:00Z", "month", "2026-03-01T00:00:00Z", "2026-03-30T10:00:00Z", "2026-02-01T00:00:00Z", "2026-03-01T00:00:00Z"}, // February is shorter
		{"2026-03-10T10:00:00Z", "month", "2026-03-01T00:00:00Z", "2026-03-10T10:00:00Z", "2026-02-01T00:00:00Z", "2026-02-10T10:00:00Z"},
		{"2026-03-30T10:00:00Z", "last-month", "2026-02-01T00:00:00Z", "2026-03-01T00:00:00Z", "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z"},
		{"2026-03-30T10:00:00Z", "week", "2026-03-30T00:00:00Z", "2026-03-30T10:00:00Z", "2026-03-23T00:00:00Z", "2026-03-23T10:00:00Z"}, // a Monday
		{"2027-01-03T23:00:00Z", "week", "2026-12-28T00:00:00Z", "2027-01-03T23:00:00Z", "2026-12-21T00:00:00Z", "2026-12-27T23:00:00Z"}, // a Sunday
		{"2027-01-03T23:00:00Z", "last-week", "2026-12-21T00:00:00Z", "2026-12-28T00:00:00Z", "2026-12-14T00:00:00Z", "2026-12-21T00:00:00Z"},
		{"2027-01-03T23:00:00Z", "last-month", "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		{"2026-04-01T01:00:00+02:00", "month", "2026-03-01T00:00:00Z", "2026-03-31T23:00:00Z", "2026-02-01T00:00:00Z", "2026-03-01T00:00:00Z"}, // still March in UTC
		{"2027-01-01T00:00:00Z", "month", "2027-01-01T00:00:00Z", "2027-01-01T00:00:01Z", "2026-12-01T00:00:00Z", "2026-12-01T00:00:01Z"},
	} {
		p := &past{}
		f, log := full()
		f.Now = at(c.now)
		h := web.New(func() status.Fleet { return f }, log, "test")
		h.Past = p
		code, page := get(t, h, "/statistics?last="+c.last)
		want := history.Query{From: at(c.from), To: at(c.to), Step: 24 * time.Hour, By: history.ByJob, Other: history.Span{From: at(c.otherFrom), To: at(c.otherTo)}}
		if code != 200 || p.asked != want {
			t.Errorf("%s at %s: status %d, asks\n%+v, want\n%+v", c.last, c.now, code, p.asked, want)
		}
		if !strings.Contains(page, `href="statistics?last=`+c.last+`" title="`) {
			t.Errorf("%s: the page has no such choice", c.last)
		}
	}
	// The history of the pretended database begins on 11 November.
	for last, want := range map[string]string{"month": " UTC, so what it is compared with is not complete.", "last-month": " UTC.", "last-week": ""} {
		f, log := full()
		f.Now = at("2026-12-15T12:00:00Z")
		h := web.New(func() status.Fleet { return f }, log, "test")
		h.Past = &past{}
		_, page := get(t, h, "/statistics?last="+last)
		found := regexp.MustCompile(`The history begins on 11 Nov 2026, \d\d:\d\d( UTC[^<]*)<`).FindStringSubmatch(page)
		if (found == nil) != (want == "") || found != nil && found[1] != want {
			t.Errorf("%s: %q, want %q", last, found, want)
		}
	}
}

func TestStatisticsSort(t *testing.T) {
	h := withPast(&past{})
	names := regexp.MustCompile(`class="name"><a href="[^"]*" title="([^"]{4})`)
	order := func(query string) (all []string) {
		_, page := get(t, h, "/statistics?"+query)
		for _, m := range names.FindAllStringSubmatch(page, -1) {
			all = append(all, m[1])
		}
		return all
	}
	for query, want := range map[string][]string{
		"":                   {"brow", "buil", "depl", "lint", "test"}, // by cost; 5, 4, 3, 2, 1
		"sort=cost&dir=up":   {"test", "lint", "depl", "buil", "brow"},
		"sort=jobs":          {"test", "buil", "lint", "brow", "depl"},
		"sort=name":          {"brow", "buil", "depl", "lint", "test"},
		"sort=name&dir=down": {"test", "lint", "depl", "buil", "brow"},
		"sort=change":        {"test", "depl", "lint", "brow", "buil"},
	} {
		if got := order(query); len(got) != 5 || query != "" && !slices.Equal(got, want) {
			t.Errorf("%q gives %v, want %v", query, got, want)
		}
	}
	// A second click turns the order round, and a third one back.
	link := regexp.MustCompile(`id="sort-jobs" href="statistics\?([^"]*)"`)
	query, seen := "", []string{}
	for range 3 {
		_, page := get(t, h, "/statistics?"+query)
		query = strings.ReplaceAll(link.FindStringSubmatch(page)[1], "&amp;", "&")
		seen = append(seen, query)
	}
	if want := []string{"sort=jobs", "dir=up&sort=jobs", "sort=jobs"}; !slices.Equal(seen, want) {
		t.Errorf("clicks lead to %v, want %v", seen, want)
	}
}

func TestStatisticsWithoutAnswer(t *testing.T) {
	p := &past{err: errors.New("the reason is secret")}
	h := withPast(p)
	for range 2 {
		if code, page := get(t, h, "/statistics"); code != 200 || !strings.Contains(page, "The database does not answer.") || strings.Contains(page, "secret") {
			t.Errorf("status %d: %s", code, page)
		}
	}
	p.err, p.empty = nil, true
	if _, page := get(t, h, "/statistics"); !strings.Contains(page, "No job has ended yet") {
		t.Error("an empty database is not explained")
	}
	f, log := full()
	h = web.New(func() status.Fleet { return f }, log, "test")
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequestWithContext(t.Context(), "GET", "/statistics", nil))
	if r.Code != 404 {
		t.Errorf("without a database: status %d", r.Code)
	}
	if _, page := get(t, h, "/"); strings.Contains(page, `href="statistics"`) {
		t.Error("a link to a page that is not there")
	}
}

func TestSpeedMetrics(t *testing.T) {
	h := withPast(&past{})
	var speed *history.Speed
	h.Speed = func() *history.Speed { return speed }
	if _, all := get(t, h, "/metrics"); strings.Contains(all, "runner_fleet_recent") || strings.Contains(all, "runner_fleet_machine") {
		t.Error("metrics about something that was not measured")
	}
	speed = &history.Speed{
		At:       now,
		Jobs:     []history.JobSpeed{{JobID: history.JobID{Repository: "example/app", Workflow: "CI", Name: `test "a"`}, Cloud: "google", Machine: "n4d-standard-8", Ran: 262.5, Runs: 31}},
		Machines: []history.MachineSpeed{{Cloud: "google", Machine: "n4d-standard-8", JobTime: 1, Measured: 1.25, Runs: 31, Busy: 0.5}, {Cloud: "aws", Machine: "m8g.2xlarge", JobTime: 1.1}, {Cloud: "verda", Machine: "CPU-TURIN.8V.32G", JobTime: 0.9}},
	}
	_, all := get(t, h, "/metrics")
	for _, want := range []string{
		`runner_fleet_recent_job_run_seconds{repository="example/app",workflow="CI",job="test \"a\"",cloud="google",type="n4d-standard-8"} 262.5`,
		`runner_fleet_machine_job_time{cloud="aws",type="m8g.2xlarge"} 1.1`, `runner_fleet_machine_job_time{cloud="verda",type="CPU-TURIN.8V.32G"} 0.9`, `runner_fleet_machine_job_time_measured{cloud="google",type="n4d-standard-8"} 1.25`,
		`runner_fleet_machine_job_time_runs{cloud="aws",type="m8g.2xlarge"} 0`, `runner_fleet_machine_slots_used_ratio{cloud="google",type="n4d-standard-8"} 0.5`,
	} {
		if !strings.Contains(all, want+"\n") {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if strings.Contains(all, `job_time_measured{cloud="aws"`) {
		t.Error("a speed that is not known")
	}
}

// The VMs have a table of their own, whose order is apart from that of the jobs.
func TestStatisticsOfVMs(t *testing.T) {
	h := withPast(&past{})
	order := func(path string) string {
		t.Helper()
		_, page := get(t, h, path)
		_, table, ok := strings.Cut(page, "<h2>VMs of the profiles</h2>")
		if !ok {
			t.Fatalf("%s has no table of the VMs", path)
		}
		var all []string
		for _, m := range regexp.MustCompile(`</svg> ([^<]+)</td><td>`).FindAllStringSubmatch(table, -1) {
			all = append(all, m[1])
		}
		return strings.Join(all, " ")
	}
	if got, want := order("/statistics?sort=jobs"), "CPU-SAMPLE.8V.32G m7a.2xlarge m7a.2xlarge c3-standard-8 n2d-standard-8"; got != want {
		t.Errorf("by cost: %s", got)
	}
	if got, want := order("/statistics?vmsort=refused"), "n2d-standard-8 CPU-SAMPLE.8V.32G m7a.2xlarge m7a.2xlarge c3-standard-8"; got != want {
		t.Errorf("by no capacity: %s", got)
	}
	if got, want := order("/statistics?vmsort=machine"), "c3-standard-8 CPU-SAMPLE.8V.32G m7a.2xlarge m7a.2xlarge n2d-standard-8"; got != want {
		t.Errorf("by machine: %s", got)
	}
	_, page := get(t, h, "/statistics?sort=jobs&vmsort=refused")
	for _, want := range []string{
		`<td class="n first">28</td>`, "Both are counted since 1 Dec, 09:00 UTC.", `id="sort-vms-cost" href="statistics?sort=jobs&amp;vmsort=cost"`, `href="statistics?sort=jobs&amp;vmdir=up&amp;vmsort=refused"`,
		`<input type="hidden" name="vmsort" value="refused">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if _, page := get(t, h, "/statistics?repository=example/app"); strings.Contains(page, "VMs of the profiles") {
		t.Error("VMs belong to all jobs, so a part of the jobs has none")
	}
}

// The figure of this month is the sum of the table of the VMs in the statistics of this month.
func TestMonth(t *testing.T) {
	f, log := full()
	f.Now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	f.Costs, f.Profiles = status.Costs{}, []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}}
	tile := func(p *past, change func(*status.Fleet)) string {
		t.Helper()
		if change != nil {
			change(&f)
		}
		h := web.New(func() status.Fleet { return f }, log, "test")
		if p != nil {
			h.Past = p
		}
		_, page := get(t, h, "/")
		_, rest, found := strings.Cut(page, "<h2>Cost this month<span>, estimated</span></h2><p>")
		if !found {
			return "none"
		}
		text, _, _ := strings.Cut(rest, "</p>")
		return text
	}
	if got := tile(&past{}, nil); got != "none" {
		t.Errorf("without any price: %s", got)
	}
	priced := func(f *status.Fleet) {
		f.Profiles[0].Variants[0].Candidates = []status.Candidate{{Machine: status.Machine{Cloud: "google", Type: "e2-standard-8"}, Price: 0.1}}
	}
	if got := tile(nil, priced); got != "none" {
		t.Errorf("without a database: %s", got)
	}
	p := &past{first: f.Now.AddDate(0, -2, 0)}
	if got, want := tile(p, nil), "$3.74 <small>29 % unused</small>"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); !p.from.Equal(want) {
		t.Errorf("asks since %s", p.from)
	}
	if _, page := get(t, withPast(p), "/statistics?last=month"); !strings.Contains(page, `<td class="n">$3.74</td>`) {
		t.Error("the statistics of this month have another sum")
	}
	if got, want := tile(&past{first: f.Now.AddDate(0, 0, -5)}, nil), "$3.74 <small>since 15 Dec</small>"; got != want {
		t.Errorf("history since the middle of the month: %s, want %s", got, want)
	}
	if got, want := tile(&past{err: errors.New("down")}, nil), `– <small class="bad" title="The database does not answer.">▲</small>`; got != want {
		t.Errorf("without an answer: %s, want %s", got, want)
	}
}
