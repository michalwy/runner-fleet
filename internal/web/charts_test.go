package web_test

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// busyDay has a history of the last hours, with a gap in which the controller did not run.
func busyDay(hours int) status.Fleet {
	f := fleet()
	f.MaxVMs, f.MaxVMHours, f.VMHours = 8, 40, 0
	var h status.History
	for at := now.Add(-time.Duration(hours) * time.Hour); !at.After(now); at = at.Add(time.Minute) {
		n := now.Sub(at).Minutes() / 5
		if n > 100 && n < 112 {
			continue
		}
		load := max(0, math.Sin(n/23)*math.Sin(n/7)+0.2*math.Sin(n))
		f.Now, f.Queues[0].Waiting, f.Queues[0].Running = at, int(9*load*load), int(11*load)
		f.VMs = make([]status.VM, min(8, int(math.Ceil(6*load))))
		f.VMHours += float64(len(f.VMs)) / 60
		h.See(f)
		if load > 0.1 && at.Minute()%5 == 0 {
			h.Start(now, status.Start{At: at, Waited: time.Second + time.Duration(load*load*200)*time.Second})
		}
	}
	f.Now, f.History, f.Starts = now, h.Points(), h.Starts()
	return f
}

func TestCharts(t *testing.T) {
	for name, f := range map[string]status.Fleet{"day": busyDay(26), "start": busyDay(0), "hour": busyDay(2)} {
		code, page := get(t, server(func() status.Fleet { return f }), "/")
		if code != 200 {
			t.Fatalf("%s: status %d: %s", name, code, page)
		}
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at them
			_ = os.WriteFile(dir+"/charts-"+name+".html", []byte(page), 0o600)
		}
		if n := strings.Count(page, "<figure>"); n != 4 || strings.Contains(page, "NaN") || strings.Contains(page, "Inf") {
			t.Errorf("%s: %d charts, want 4 with numbers", name, n)
		}
		for _, want := range []string{"max_vms 8", "max_vm_hours_per_day 40", "11:50 to 12:00 UTC"} {
			if !strings.Contains(page, want) && name != "start" {
				t.Errorf("%s: the page lacks %q", name, want)
			}
		}
	}
	if _, page := get(t, server(fleet), "/"); strings.Contains(page, "<figure>") {
		t.Error("charts without a history")
	}
}

func TestHistoryPage(t *testing.T) {
	f := busyDay(26)
	for query, want := range map[string]struct {
		rows int
		last string
	}{"": {1 + 6*24 + 1 - 5, "Tue 11:50 to 12:00"}, "?last=6h": {1 + 6*30 + 1, "Tue 11:58 to 12:00"}, "?last=1h": {1 + 60 + 1, "Tue 11:59 to 12:00"}} {
		code, page := get(t, server(func() status.Fleet { return f }), "/history"+query)
		if code != 200 || strings.Count(page, "<tr>") != want.rows || !strings.Contains(page, want.last) {
			t.Errorf("%q: status %d, %d rows, want %d", query, code, strings.Count(page, "<tr>"), want.rows)
		}
		if query != "" && !strings.Contains(page, `href="./`+query+`"`) {
			t.Errorf("%q: the way back forgets the choice", query)
		}
	}
}

// The choice is in the address, so it stays when the page is loaded again.
func TestPeriods(t *testing.T) {
	f := busyDay(26)
	h := server(func() status.Fleet { return f })
	for query, want := range map[string][]string{
		"":           {"<h2>Last 24 hours</h2>", `<a href="?last=24h" aria-current="true">`, "within 10m,", ">06:00</text>", "11:50 to 12:00 UTC"},
		"?last=year": {"<h2>Last 24 hours</h2>"},
		"?last=6h":   {"<h2>Last 6 hours</h2>", `<a href="?last=6h" aria-current="true">`, "within 2m,", ">11:00</text>", "11:58 to 12:00 UTC", `href="history?last=6h"`},
		"?last=1h":   {"<h2>Last hour</h2>", `<a href="?last=1h" aria-current="true">`, "within 1m,", ">11:50</text>", "<h3>VM hours, rolling 24 hours</h3>", "11:59 to 12:00 UTC", `href="log?last=1h"`},
	} {
		_, page := get(t, h, "/"+query)
		for _, text := range want {
			if !strings.Contains(page, text) {
				t.Errorf("%q: the page lacks %q", query, text)
			}
		}
		if n := strings.Count(page, "<figure>"); n != 4 || strings.Contains(page, "NaN") {
			t.Errorf("%q: %d charts", query, n)
		}
	}
}

// After a start without Prometheus only the waits of the time before are known. They must not look like a time without VMs.
func TestOnlyWaits(t *testing.T) {
	f := busyDay(0)
	f.Starts = []status.Start{{At: now.Add(-5 * time.Hour), Waited: 75 * time.Second}, {At: now.Add(-5 * time.Hour)}, {At: now.Add(-30 * time.Hour), Waited: time.Hour}}
	h := server(func() status.Fleet { return f })
	_, page := get(t, h, "/")
	if !strings.Contains(page, "07:00 to 07:10 UTC\nLongest wait: 1m15s\nJobs that got a runner: 2") || strings.Contains(page, "07:00 to 07:10 UTC\nVMs") {
		t.Error("the page does not show the wait alone")
	}
	if _, page := get(t, h, "/history"); !strings.Contains(page, `to 07:10</td><td></td>`) || strings.Count(page, "<tr>") != 3 {
		t.Error("the table does not show the wait alone")
	}
}
