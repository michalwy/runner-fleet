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
	for at := now.Add(-time.Duration(hours) * time.Hour); !at.After(now); at = at.Add(5 * time.Minute) {
		n := now.Sub(at).Minutes() / 5
		if n > 100 && n < 112 {
			continue
		}
		load := max(0, math.Sin(n/23)*math.Sin(n/7)+0.2*math.Sin(n))
		f.Now, f.Queues[0].Waiting, f.Queues[0].Running = at, int(9*load*load), int(11*load)
		f.VMs = make([]status.VM, min(8, int(math.Ceil(6*load))))
		f.VMHours += float64(len(f.VMs)) / 12
		h.See(f)
		if load > 0.1 {
			h.Start(at, time.Second+time.Duration(load*load*200)*time.Second)
		}
	}
	f.Now, f.History = now, h.Points()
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
	code, page := get(t, server(func() status.Fleet { return f }), "/history")
	if code != 200 || strings.Count(page, "<tr>") != len(f.History)+1 || !strings.Contains(page, "Tue 11:50 to 12:00") {
		t.Errorf("status %d, %d rows for %d points", code, strings.Count(page, "<tr>"), len(f.History))
	}
}
