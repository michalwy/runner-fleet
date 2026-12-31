package history_test

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// now is in the middle of a day.
var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// database returns the file with the address of an empty part of the database in RUNNER_FLEET_TEST_POSTGRES.
func database(t *testing.T) string {
	at := os.Getenv("RUNNER_FLEET_TEST_POSTGRES")
	if at == "" {
		t.Skip("needs RUNNER_FLEET_TEST_POSTGRES=postgresql://user:password@host/database")
	}
	c, err := pgx.Connect(t.Context(), at)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err := c.Exec(t.Context(), "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = c.Exec(context.WithoutCancel(t.Context()), "DROP SCHEMA "+name+" CASCADE")
		_ = c.Close(context.WithoutCancel(t.Context()))
	})
	u, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	file := filepath.Join(t.TempDir(), "url")
	if err := os.WriteFile(file, []byte(u.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func open(t *testing.T, fleet, file string) *history.Postgres {
	p, err := history.OpenPostgres(t.Context(), fleet, file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func migrate(t *testing.T, p *history.Postgres) {
	if err := p.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func machine(cloud, kind string) status.Machine {
	return status.Machine{Cloud: cloud, Type: kind, Zone: "europe-west1-b", Spot: true}
}

func month() history.Query {
	return history.Query{From: now.Add(-12*time.Hour - 29*24*time.Hour), To: now, Step: 24 * time.Hour, By: history.ByJob}
}

// fill saves the jobs of two months. On the fast machine everything takes half as long, and the second job became slower by a half.
func fill(t *testing.T, p *history.Postgres) {
	var vms []history.VM
	var jobs []status.Job
	for day := range 60 {
		for i, kind := range []string{"slow-8", "fast-8"} {
			name := fmt.Sprintf("example-%06x%02x", day, i)
			at := now.Add(-time.Duration(day)*24*time.Hour - 2*time.Hour)
			vms = append(vms, history.VM{
				Name: name, Profile: "fleet", Machine: machine([]string{"google", "aws"}[i], kind), Slots: 4, Price: 0.4, JobTime: []float64{1, 0.7}[i], Created: at, Seen: at.Add(time.Hour),
			})
			for part := range 4 {
				if day >= 30 && i == 1 && part > 0 {
					continue // the fast machine is rare at first
				}
				ran := time.Duration(20/(i+1)) * time.Minute
				job := status.Job{
					Name: fmt.Sprintf("test (%d/4)", part+1), Workflow: "CI", Repository: "example/app", Profile: "fleet", Runner: fmt.Sprintf("%s-%04x", name, part),
					URL: "https://github.com/example/app/actions/runs/1", Result: "succeeded", Ended: at.Add(ran), Waited: time.Duration(10*(part+1)) * time.Second, Ran: ran,
				}
				jobs = append(jobs, job)
				job.Name, job.Repository, job.Runner = "e2e", "example/shop", fmt.Sprintf("%s-1%03x", name, part)
				if day < 30 {
					job.Ran = job.Ran * 3 / 2
				}
				if part == 0 && day == 3 && i == 0 {
					job.Result, job.Lost = "failed", true
				}
				jobs = append(jobs, job)
			}
		}
	}
	if err := p.Save(t.Context(), jobs, vms); err != nil {
		t.Fatal(err)
	}
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6*max(1, math.Abs(want)) {
		t.Errorf("%s: %g, want %g", what, got, want)
	}
}

func report(t *testing.T, p *history.Postgres, q history.Query) *history.Report {
	t.Helper()
	r, err := p.Report(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReport(t *testing.T) {
	p := open(t, "example", database(t))
	if r := report(t, p, month()); r.Now.Jobs != 0 || !r.Since.IsZero() || len(r.Groups) != 0 {
		t.Errorf("an empty database: %+v", r)
	}
	migrate(t, p)
	fill(t, p)
	r := report(t, p, month())
	if r.Now.Jobs != 30*16 || r.Now.Failed != 1 || r.Now.Lost != 1 || r.Now.Priced != 30*16 || r.Before.Jobs != 29*10 || len(r.Steps) != 30 || len(r.Last) != 50 {
		t.Errorf("%+v before: %+v; %d steps, %d jobs", r.Now, r.Before, len(r.Steps), len(r.Last))
	}
	week := month()
	week.Other = history.Span{From: week.From.AddDate(0, 0, -10), To: week.From.AddDate(0, 0, -3)}
	if other := report(t, p, week); other.Before.Jobs != 7*10 || other.Now.Jobs != r.Now.Jobs {
		t.Errorf("compared with 7 days: %+v", other.Before)
	}
	near(t, "wait", r.Now.Waited, 25)
	// 4 slots for 0.4 USD: 0.1 USD for each hour. In a day 4 x (20 + 10) and 4 x (30 + 15) minutes.
	near(t, "cost", r.Now.Cost, 30*0.1*300/60)
	near(t, "VMs", r.VMCost, 30*2*0.4)
	near(t, "idle", r.Idle(), 30*(0.8-0.5))
	near(t, "change", r.Change, math.Pow(1.5, 239.0/479)) // of 480 one failed, which counts for no time
	if len(r.Groups) != 2 {
		t.Fatalf("groups: %+v", r.Groups)
	}
	for _, g := range r.Groups {
		want := map[string]float64{"test": 1, "e2e": 1.5}[g.Name]
		near(t, "change of "+g.Name, g.Change, want) // although the fast machine has more of the jobs now
		if len(g.Trend) != 30 || g.Trend[29] == 0 || g.Workflow != "CI" {
			t.Errorf("%+v", g)
		}
	}
	if r.Last[0].Machine == "" || r.Last[0].Cost == 0 || r.Last[0].Ended.Before(r.Last[1].Ended) {
		t.Errorf("the last job: %+v", r.Last[0])
	}
	if !reflect.DeepEqual(r.Repositories, []string{"example/app", "example/shop"}) || !reflect.DeepEqual(r.MachineTypes, []string{"fast-8", "slow-8"}) || len(r.Jobs) != 2 {
		t.Errorf("choices: %v, %v, %v", r.Repositories, r.MachineTypes, r.Jobs)
	}

	q := month()
	q.By = history.ByMachine
	for _, g := range report(t, p, q).Groups {
		near(t, "measured time of "+g.Machine, g.Measured, map[string]float64{"slow-8": 1.4, "fast-8": 0.7}[g.Machine]) // twice as long
		near(t, "configured time of "+g.Machine, g.JobTime, map[string]float64{"slow-8": 1, "fast-8": 0.7}[g.Machine])
	}
	q.By, q.Repository = history.ByRepository, "example/shop"
	if r := report(t, p, q); len(r.Groups) != 1 || r.Now.Jobs != 240 || len(r.Repositories) != 2 || len(r.Jobs) != 1 || r.VMCost != 0 {
		t.Errorf("one repository: %+v", r.Now)
	}
	q = month()
	q.Result = history.Lost
	if r := report(t, p, q); r.Now.Jobs != 1 || !r.Last[0].Lost {
		t.Errorf("lost: %+v", r.Now)
	}
	q = month()
	q.Job, q.Cloud = history.JobID{Repository: "example/app", Workflow: "CI", Name: "test"}, "aws"
	if r := report(t, p, q); r.Now.Jobs != 120 || len(r.Machines) != 1 || len(r.Slowest) != 50 || r.Slowest[0].Ran != 10*time.Minute {
		t.Errorf("one job at one cloud: %+v", r.Now)
	}
}

// What a new controller does not know does not replace what the one before knew, and fleets do not see each other.
func TestSaveAgain(t *testing.T) {
	file := database(t)
	p, other := open(t, "example", file), open(t, "other", file)
	migrate(t, p)
	vm := history.VM{Name: "example-1", Profile: "fleet", Variant: "cheap", Machine: machine("google", "slow-8"), Slots: 2, Price: 1, JobTime: 1, Created: now.Add(-3 * time.Hour), Seen: now.Add(-2 * time.Hour)}
	job := status.Job{Name: "test", Repository: "example/app", Profile: "fleet", Runner: "example-1-ab", Result: "failed", Ended: now.Add(-time.Hour), Waited: time.Minute, Ran: time.Hour, Lost: true}
	if err := p.Save(t.Context(), []status.Job{job}, []history.VM{vm}); err != nil {
		t.Fatal(err)
	}
	vm.Variant, vm.Price, vm.JobTime, vm.Seen = "", 0, 0, now
	job.Waited, job.Lost, job.Workflow = 0, false, "CI"
	for range 2 {
		if err := p.Save(t.Context(), []status.Job{job}, []history.VM{vm}); err != nil {
			t.Fatal(err)
		}
	}
	q := month()
	r := report(t, p, q)
	if r.Now.Jobs != 1 || r.Now.Lost != 1 || r.Now.Waited != 60 || r.Now.Cost != 0.5 || r.VMCost != 3 || r.Last[0].Workflow != "CI" {
		t.Errorf("%+v, VMs %v", r.Now, r.VMCost)
	}
	if r := report(t, other, q); r.Now.Jobs != 0 || r.VMCost != 0 {
		t.Errorf("the other fleet has %+v", r.Now)
	}
	if err := p.Forget(t.Context(), now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r := report(t, p, q); r.Now.Jobs != 0 || r.VMCost != 3 {
		t.Errorf("after the end of its time: %+v, VMs %v", r.Now, r.VMCost)
	}
}

func TestNoDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "url")
	p := open(t, "example", file) // the fleet starts all the same
	if err := p.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), file) {
		t.Errorf("without the file: %v", err)
	}
	for _, bad := range []string{"", "a-secret", "postgresql://me:a-secret@[host/x", "postgresql://me:a-secret@host:port/x", "postgresql://me:a-secret@127.0.0.1:1/x"} {
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := p.Migrate(t.Context()); err == nil || strings.Contains(err.Error(), "a-secret") {
			t.Errorf("%q: %v", bad, err)
		}
		if _, err := p.Report(t.Context(), month()); err == nil || strings.Contains(err.Error(), "a-secret") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// The file comes, or becomes right, while the controller runs.
func TestLateFile(t *testing.T) {
	right := database(t)
	file := filepath.Join(t.TempDir(), "url")
	p := open(t, "example", file)
	if err := p.Migrate(t.Context()); err == nil {
		t.Fatal("there is no file")
	}
	at, err := os.ReadFile(right)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, at, 0o600); err != nil {
		t.Fatal(err)
	}
	migrate(t, p)
	one(t, p, 0)
}

func TestElsewhere(t *testing.T) {
	file := database(t)
	p := open(t, "example", file)
	if jobs, read, err := p.Elsewhere(t.Context(), now); err != nil || len(jobs)+len(read) > 0 {
		t.Errorf("before the first step: %v, %v, %v", jobs, read, err)
	}
	migrate(t, p)
	full := status.Job{
		ID: 7, Name: "docs (1/2)", Workflow: "CI", Repository: "example/app", Runner: "GitHub Actions 1", URL: "https://github.com/example/app/actions/runs/1", Result: "succeeded",
		Ended: now.Add(-time.Hour), Waited: 5 * time.Second, Ran: 61 * time.Second, Cost: 0.012, Place: "GitHub", Machine: "ubuntu-24.04",
		Trigger: status.Trigger{Event: "pull_request", Branch: "fix", PR: 12},
	}
	old := full
	old.ID, old.Ended = 6, now.Add(-48*time.Hour)
	for range 2 { // the same again changes nothing
		if err := p.SaveElsewhere(t.Context(), []status.Job{full, old}, map[string]time.Time{"example/app": now}, nil); err != nil {
			t.Fatal(err)
		}
	}
	jobs, read, err := p.Elsewhere(t.Context(), now.Add(-24*time.Hour))
	if err != nil || len(jobs) != 1 || !read["example/app"].Equal(now) {
		t.Fatalf("%+v, %v, %v", jobs, read, err)
	}
	jobs[0].Ended = jobs[0].Ended.UTC()
	if jobs[0] != full {
		t.Errorf("%+v", jobs[0])
	}
	if r := report(t, p, fleet()); r.Now.Jobs != 0 {
		t.Errorf("%d jobs of the fleet", r.Now.Jobs)
	}
	if err := p.Forget(t.Context(), now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if jobs, _, err := p.Elsewhere(t.Context(), now.Add(-72*time.Hour)); err != nil || len(jobs) != 1 {
		t.Errorf("%d jobs, %v", len(jobs), err)
	}
	if other, read, err := open(t, "another", file).Elsewhere(t.Context(), now.Add(-72*time.Hour)); err != nil || len(other)+len(read) > 0 {
		t.Errorf("of another fleet: %v, %v, %v", other, read, err)
	}
}

func TestReportElsewhere(t *testing.T) {
	p := open(t, "example", database(t))
	migrate(t, p)
	fill(t, p)
	alone := report(t, p, month())
	if alone.Now.Elsewhere != 0 || len(alone.Places) != 0 {
		t.Errorf("%+v", alone.Now)
	}
	var jobs []status.Job
	for i := range 60 {
		jobs = append(jobs, status.Job{ID: int64(i), Name: "test (1/2)", Workflow: "CI", Repository: "example/app", Runner: fmt.Sprint("r", i), Result: "succeeded", Ended: now.Add(-10*time.Minute - time.Duration(i)*7*time.Hour),
			Waited: 2 * time.Second, Ran: 5 * time.Minute, Cost: 0.01, Place: []string{"GitHub", "Ubicloud"}[i%2], Machine: []string{"ubuntu-24.04", "ubicloud-standard-4"}[i%2]})
	}
	if err := p.SaveElsewhere(t.Context(), jobs, nil, nil); err != nil {
		t.Fatal(err)
	}
	r := report(t, p, month())
	if r.Now.Jobs != alone.Now.Jobs+60 || r.Now.Elsewhere != 60 || !reflect.DeepEqual(r.Places, []string{"GitHub", "Ubicloud"}) || r.Last[0].Place != "GitHub" || r.Last[0].Machine != "ubuntu-24.04" {
		t.Errorf("%+v, %v, %+v", r.Now, r.Places, r.Last[0])
	}
	near(t, "cost", r.Now.Cost, alone.Now.Cost+0.6)
	near(t, "cost elsewhere", r.Now.ElsewhereCost, 0.6)
	near(t, "unused", r.Idle(), alone.Idle())
	near(t, "wait of the fleet", r.Now.FleetWaited, alone.Now.Waited)
	for _, g := range r.Groups {
		if want := map[string]int{"test": 4, "e2e": 2}[g.Name]; len(g.Spots) != want {
			t.Errorf("%s ran in %v", g.Name, g.Spots)
		}
	}
	q := month()
	q.Where = history.Fleet
	if r := report(t, p, q); r.Now != alone.Now || !q.All() || r.VMCost != alone.VMCost {
		t.Errorf("only the fleet: %+v, want %+v", r.Now, alone.Now)
	}
	q.Where = "Ubicloud"
	if r := report(t, p, q); r.Now.Jobs != 30 || r.VMCost != 0 || len(r.Places) != 2 {
		t.Errorf("only Ubicloud: %+v", r)
	}
	q = month()
	q.By = history.ByPlace
	if r := report(t, p, q); len(r.Groups) != 3 {
		t.Errorf("by place: %+v", r.Groups)
	}
	q.By = history.ByMachine
	for _, g := range report(t, p, q).Groups {
		if g.Place == "" { // the reference is still one of the fleet
			near(t, "measured time of "+g.Machine, g.Measured, map[string]float64{"slow-8": 1.4, "fast-8": 0.7}[g.Machine])
		} else if g.Measured == 0 {
			t.Errorf("%+v", g)
		}
	}
	speed, err := p.Speed(t.Context(), now)
	if err != nil || len(speed.Machines) != 2 {
		t.Errorf("the speed is only about the fleet: %+v, %v", speed, err)
	}
}

// A new version shows the statistics before the first controller has brought the tables to what it needs.
func TestReportBeforeStep(t *testing.T) {
	for n := 1; n < history.Steps(); n++ {
		data, err := os.ReadFile(fmt.Sprintf("testdata/%04d.sql", n))
		if err != nil {
			t.Fatal(err)
		}
		file := database(t)
		p := open(t, "example", file)
		if err := p.MigrateTo(t.Context(), n); err != nil {
			t.Fatal(err)
		}
		run(t, file, string(data))
		if r := report(t, p, month()); r.Now.Jobs == 0 || r.Since.IsZero() {
			t.Errorf("after step %d: %+v", n, r.Now)
		}
		if past, err := p.Day(t.Context(), time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)); err != nil || len(past.Jobs) != 1 || (past.Jobs[0].Trigger == status.Trigger{}) != (n < 4) {
			t.Errorf("the day after step %d: %+v, %v", n, past.Jobs, err)
		}
		if _, _, err := p.Elsewhere(t.Context(), now.Add(-7*24*time.Hour)); err != nil {
			t.Errorf("elsewhere after step %d: %v", n, err)
		}
		if vms, since, err := p.Machines(t.Context(), now.Add(-7*24*time.Hour), now); err != nil || len(vms) != 1 || vms[0].Created != 1 || since.IsZero() != (n < 5) {
			t.Errorf("VMs after step %d: %+v, %v, %v", n, vms, since, err)
		}
	}
}

// An earlier version counted the list price for jobs that were free. They are corrected once it is known that the repository is public.
// What had no place gets the one that the configuration has for it now.
func TestSettle(t *testing.T) {
	file := database(t)
	p := open(t, "example", file)
	migrate(t, p)
	job := func(id int64, place, machine, runner string) status.Job {
		return status.Job{ID: id, Name: "a", Repository: "example/app", Runner: runner, Result: "succeeded", Ended: now.Add(-time.Duration(id) * time.Hour), Ran: 61 * time.Second, Place: place, Machine: machine}
	}
	jobs := []status.Job{job(1, "Other", "linux", "bench-1"), job(2, "Other", "arm64", "lab"), job(3, "Other", "linux", "x"), job(4, "Gone", "linux", "bench-1"), job(5, "Other", "linux", "plain")}
	if err := p.SaveElsewhere(t.Context(), jobs, nil, nil); err != nil {
		t.Fatal(err)
	}
	nothing, usd := 0.0, 0.01
	for range 2 { // each start does it again
		if err := p.Settle(t.Context(), "Other", func(_, runner string) (string, *float64) {
			switch runner {
			case "bench-1":
				return "Workshop", &nothing
			case "lab":
				return "Lab", &usd
			case "plain":
				return "Plain", nil
			}
			return "", nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	jobs[0].Place, jobs[0].Free = "Workshop", true
	jobs[1].Place, jobs[1].Cost = "Lab", 0.02
	jobs[4].Place = "Plain"
	found, _, err := p.Elsewhere(t.Context(), now.Add(-24*time.Hour))
	if err != nil || len(found) != len(jobs) {
		t.Fatalf("%+v, %v", found, err)
	}
	for i, j := range found {
		j.Ended = jobs[i].Ended
		if j != jobs[i] {
			t.Errorf("%+v, want %+v", j, jobs[i])
		}
	}
	if r := report(t, p, month()); r.Now.Priced != 1 || r.Now.Free != 1 || r.Now.Jobs != 5 {
		t.Errorf("%+v", r.Now)
	}
}

func TestFree(t *testing.T) {
	file := database(t)
	p := open(t, "example", file)
	if err := p.MigrateTo(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	for i, j := range [][3]string{
		{"example/app", "GitHub", "Ubuntu-latest"}, {"example/app", "GitHub", "macos-15-xlarge"}, {"example/app", "Ubicloud", "ubicloud-standard-2"}, {"example/web", "GitHub", "ubuntu-24.04"},
		{"example/api", "GitHub", "ubuntu-24.04"},
	} {
		run(t, file, fmt.Sprintf(`INSERT INTO elsewhere (fleet, id, repository, name, job, url, place, machine, runner, result, ended, ran, cost)
VALUES ('example', %d, '%s', 'a', 'a', '', '%s', '%s', 'r%d', 'succeeded', '%s', 60, 0.01)`, i, j[0], j[1], j[2], i, now.Add(-time.Hour).Format(time.RFC3339)))
	}
	near(t, "cost before the step", report(t, p, month()).Now.Cost, 0.05)
	if jobs, _, err := p.Elsewhere(t.Context(), now.Add(-24*time.Hour)); err != nil || len(jobs) != 5 || !jobs[0].Unsure || jobs[0].Cost != 0.01 {
		t.Errorf("before the step: %+v, %v", jobs, err)
	}
	migrate(t, p)
	near(t, "cost as long as nobody knows more", report(t, p, month()).Now.Cost, 0.05)
	save := func(jobs []status.Job, public map[string]bool) {
		t.Helper()
		if err := p.SaveElsewhere(t.Context(), jobs, nil, public); err != nil {
			t.Fatal(err)
		}
	}
	save(nil, map[string]bool{"example/app": true, "example/web": false})
	r := report(t, p, month())
	near(t, "cost", r.Now.Cost, 0.04)
	if r.Now.Priced != 4 || r.Now.Free != 1 || r.Now.Jobs != 5 {
		t.Errorf("%+v", r.Now)
	}
	save(nil, map[string]bool{"example/app": false, "example/web": true}) // later that changes nothing of what is known
	near(t, "cost later", report(t, p, month()).Now.Cost, 0.04)
	save([]status.Job{{ID: 9, Name: "b", Repository: "example/app", Runner: "r9", Result: "succeeded", Ended: now.Add(-time.Minute), Ran: time.Minute, Place: "GitHub", Machine: "ubuntu-24.04", Free: true}}, nil)
	if r := report(t, p, month()); !r.Last[0].Free || r.Last[0].Cost != 0 {
		t.Errorf("%+v", r.Last[0])
	}
	jobs, _, err := p.Elsewhere(t.Context(), now.Add(-24*time.Hour))
	for _, j := range jobs {
		if j.Free != (j.ID == 0 || j.ID == 9) || j.Unsure != (j.ID == 4) || (j.Cost == 0) != j.Free {
			t.Errorf("%+v", j)
		}
	}
	if err != nil {
		t.Error(err)
	}
}

func TestMinutes(t *testing.T) {
	file := database(t)
	p := open(t, "example", file)
	if all, err := p.Minutes(t.Context(), now.Add(-time.Hour), now); err != nil || all != nil {
		t.Errorf("before the first step: %+v, %v", all, err)
	}
	migrate(t, p)
	job := func(id int64, machine string, ago, ran time.Duration, free bool) status.Job {
		return status.Job{ID: id, Name: "a", Repository: "example/app", Runner: fmt.Sprint(id), Result: "succeeded", Ended: now.Add(-ago), Ran: ran, Place: "GitHub", Machine: machine, Free: free}
	}
	jobs := []status.Job{
		job(1, "ubuntu-24.04", 2*time.Hour, 61*time.Second, false), job(2, "ubuntu-24.04", time.Hour, 5*time.Second, false), job(3, "ubuntu-24.04", time.Hour, 3*time.Minute, true),
		job(4, "windows-2025", time.Hour, time.Minute, false), job(5, "ubuntu-24.04", 3*time.Hour, time.Hour, false), job(6, "ubuntu-24.04", 0, time.Hour, false),
	}
	if err := p.SaveElsewhere(t.Context(), jobs, nil, nil); err != nil {
		t.Fatal(err)
	}
	all, err := p.Minutes(t.Context(), now.Add(-2*time.Hour), now)
	got := map[status.Minutes]bool{}
	for _, m := range all {
		got[m] = true
	}
	for _, want := range []status.Minutes{{Place: "GitHub", Machine: "ubuntu-24.04", Minutes: 3}, {Place: "GitHub", Machine: "ubuntu-24.04", Free: true, Minutes: 3}, {Place: "GitHub", Machine: "windows-2025", Minutes: 1}} {
		if !got[want] || len(got) != 3 {
			t.Errorf("%+v is not in %+v, %v", want, all, err)
		}
	}
}

// Jobs on free minutes are in no cost, and what they saved is known also after a restart.
func TestIncluded(t *testing.T) {
	p := open(t, "example", database(t))
	migrate(t, p)
	job := func(id int64, cost, saved float64) status.Job {
		return status.Job{ID: id, Name: "a", Repository: "example/app", Runner: fmt.Sprint(id), Result: "succeeded", Ended: now.Add(-time.Duration(id) * time.Minute), Ran: time.Minute, Place: "Example",
			Machine: "example-2", Cost: cost, Saved: saved, Included: saved > 0}
	}
	save := func(jobs ...status.Job) {
		t.Helper()
		if err := p.SaveElsewhere(t.Context(), jobs, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	save(job(1, 0.01, 0), job(2, 0, 0.02), job(3, 0.04, 0))
	save(job(3, 0, 0.04)) // that was not known at first
	r := report(t, p, month())
	near(t, "cost", r.Now.Cost, 0.01)
	near(t, "cost elsewhere", r.Now.ElsewhereCost, 0.01)
	near(t, "saved", r.Now.Saved, 0.06)
	if r.Now.Included != 2 || r.Now.Priced != 1 || r.Now.Free != 0 || !r.Last[1].Included || r.Last[1].Cost != 0 || r.Last[1].Saved != 0.02 {
		t.Errorf("%+v, %+v", r.Now, r.Last)
	}
	jobs, _, err := p.Elsewhere(t.Context(), now.Add(-time.Hour))
	if err != nil || len(jobs) != 3 || jobs[0].Included || jobs[0].Cost != 0.01 || !jobs[2].Included || jobs[2].Cost != 0 || jobs[2].Saved != 0.04 {
		t.Errorf("%+v, %v", jobs, err)
	}
	// The place still counts them.
	if all, err := p.Minutes(t.Context(), now.Add(-time.Hour), now); err != nil || len(all) != 1 || all[0].Free || all[0].Minutes != 3 {
		t.Errorf("%+v, %v", all, err)
	}
}
