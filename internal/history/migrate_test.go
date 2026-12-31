package history_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// run executes SQL in the database of a file.
func run(t *testing.T, file, sql string) {
	t.Helper()
	at, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(t.Context(), strings.TrimSpace(string(at)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(t.Context())) }()
	if _, err := c.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

// one saves a job on a VM and checks that the report has it.
func one(t *testing.T, p *history.Postgres, before int) {
	t.Helper()
	vm := history.VM{Name: "example-2", Profile: "fleet", Machine: machine("google", "slow-8"), Slots: 2, Price: 1, Created: now.Add(-3 * time.Hour), Seen: now}
	job := status.Job{Name: "new", Repository: "example/app", Profile: "fleet", Runner: "example-2-ab", Result: "succeeded", Ended: now.Add(-time.Hour), Ran: time.Hour}
	if err := p.Save(t.Context(), []status.Job{job}, []history.VM{vm}); err != nil {
		t.Fatal(err)
	}
	if r := report(t, p, fleet()); r.Now.Jobs != before+1 {
		t.Errorf("%d jobs, want %d", r.Now.Jobs, before+1)
	}
}

func fleet() history.Query { q := month(); q.Where = history.Fleet; return q }

// Whatever an earlier version has saved is there after an update. A new step needs a file with the data of the one before it.
func TestEarlierTables(t *testing.T) {
	for n := 1; n <= history.Steps(); n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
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
			for range 2 { // the second time there is nothing to do
				if err := p.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			r := report(t, p, fleet())
			if r.Now.Jobs != 2 || r.Now.Failed != 1 || r.Now.Priced != 1 || len(r.Last) != 2 || r.Last[0].Name != "test (1/2)" || r.Last[0].Machine != "slow-8" {
				t.Errorf("%+v", r)
			}
			near(t, "cost", r.Now.Cost, 0.5)
			used := map[bool]status.Usage{true: {CPU: 5400, CPUWait: 60, Memory: 3e9, Processes: 2.5e9, Files: 1e9, WithCache: 6e9, Written: 4e6}}[n >= 7]
			if r.Last[0].Usage != used || r.Last[1].Usage != (status.Usage{}) || r.Now.WithUsage != map[bool]int{true: 1}[n >= 7] {
				t.Errorf("what they used: %+v", r.Last)
			}
			one(t, p, 2)
			vms, since, err := p.Machines(t.Context(), now.Add(-7*24*time.Hour), now)
			if want := map[bool]int{true: 1}[n >= 5]; err != nil || len(vms) < 1 || vms[0].Variant != "cheap" && vms[len(vms)-1].Variant != "cheap" || since.IsZero() {
				t.Errorf("VMs: %+v, %v, %v", vms, since, err)
			} else if v := vms[slices.IndexFunc(vms, func(v history.VMs) bool { return v.Variant == "cheap" })]; v.Taken != want || v.Refused != want || v.Created != 1 {
				t.Errorf("VMs: %+v", v)
			}
			past, err := p.Day(t.Context(), now)
			if want := map[bool]int{true: 2}[n >= 6]; err != nil || len(past.Lines[status.Machine{Cloud: "verda", Type: "slow-8", Zone: "FIN-01", Spot: true}]) != want {
				t.Errorf("prices: %+v, %v", past.Lines, err)
			}
			answers, err := p.Answers(t.Context(), now.Add(-7*24*time.Hour))
			if want := map[bool]int{true: 1}[n >= 9]; err != nil || len(answers) != want || want == 1 && (len(answers[0].Jobs) != 1 || answers[0].Jobs[0].Kind != "test") {
				t.Errorf("answers: %+v, %v", answers, err)
			}
			others, read, err := p.Elsewhere(t.Context(), now.Add(-7*24*time.Hour))
			want := map[bool]int{true: 1}[n >= 2]
			if err != nil || len(others) != want+map[bool]int{true: 1}[n >= 8] || len(read) != want {
				t.Errorf("elsewhere: %+v, %v, %v", others, read, err)
			}
			for _, j := range others {
				if j.Included != (j.ID == 8) {
					t.Errorf("free minutes: %+v", j)
				}
				if j.Included {
					continue
				}
				if j.Unsure != (n < 3) || j.Free != (n >= 3) {
					t.Errorf("free: %+v", j)
				}
				if want := map[bool]status.Trigger{true: {Event: "push", Branch: "main"}}[n >= 4]; j.Trigger != want {
					t.Errorf("what it ran for: %+v", j)
				}
			}
		})
	}
}

// Somebody goes back to this version, or it still runs during an update.
func TestLaterTables(t *testing.T) {
	file := database(t)
	p := open(t, "example", file)
	if err := p.MigrateTo(t.Context(), history.Steps(), "ALTER TABLE jobs ADD COLUMN later text; CREATE TABLE later (a text)", "CREATE INDEX later_a ON later (a)"); err != nil {
		t.Fatal(err)
	}
	old := open(t, "example", file)
	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	one(t, old, 0)
}

func TestBrokenStep(t *testing.T) {
	p := open(t, "example", database(t))
	if err := p.MigrateTo(t.Context(), history.Steps(), "CREATE TABLE half (a text); SELECT * FROM missing"); err == nil {
		t.Fatal("a broken step should fail")
	}
	one(t, p, 0) // those before it are done
	// Nothing of the broken one stays, so a corrected one works.
	if err := p.MigrateTo(t.Context(), history.Steps(), "CREATE TABLE half (a text)"); err != nil {
		t.Error(err)
	}
}

func TestMigrateTogether(t *testing.T) {
	file := database(t)
	// Without the lock the second one would fail, because the table is there already.
	const slow = "CREATE TABLE once (a text); SELECT pg_sleep(0.2)"
	fails := make(chan error)
	for range 4 {
		p := open(t, "example", file)
		go func() { fails <- p.MigrateTo(t.Context(), history.Steps(), slow) }()
	}
	for range 4 {
		if err := <-fails; err != nil {
			t.Error(err)
		}
	}
}

// The database moves to another server, and the old one still answers, but takes no changes.
func TestFailover(t *testing.T) {
	file := database(t)
	p := open(t, "example", file)
	migrate(t, p)
	one(t, p, 0)
	if err := p.Demote(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(t.Context(), []status.Job{{Runner: "a-b", Ended: now}}, nil); err == nil {
		t.Fatal("the old server should refuse")
	}
	one(t, p, 0) // with a new connection

	at, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.TrimSpace(string(at))+"&default_transaction_read_only=on"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := open(t, "example", file).Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), "read only") {
		t.Errorf("a server that only copies another one should not be used: %v", err)
	}
}
