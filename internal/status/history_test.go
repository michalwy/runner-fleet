package status

import (
	"reflect"
	"testing"
	"time"
)

func TestHistory(t *testing.T) {
	noon := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	see := func(h *History, at time.Time, vms, waiting int) {
		h.See(Fleet{Now: at, VMs: make([]VM, vms), Queues: []Queue{{Waiting: waiting, Running: 1}, {Waiting: 1}}, VMHours: 2})
	}
	var h History
	see(&h, noon, 3, 0)
	see(&h, noon.Add(50*time.Second), 1, 4)
	h.Start(noon.Add(9*time.Minute), Start{noon.Add(9 * time.Minute), time.Minute})
	h.Start(noon.Add(9*time.Minute), Start{noon.Add(8 * time.Minute), time.Second})
	see(&h, noon.Add(35*time.Minute), 1, 0)
	first := Point{Start: noon, VMs: 3, Waiting: 5, Running: 1, VMHours: 2}
	last := Point{Start: noon.Add(35 * time.Minute), VMs: 1, Waiting: 1, Running: 1, VMHours: 2}
	if got := h.Points(); !reflect.DeepEqual(got, []Point{first, last}) {
		t.Errorf("got %+v", got)
	}
	if a, b := h.LongestWait(noon.Add(18*time.Minute)), h.LongestWait(noon.Add(19*time.Minute)); a != time.Minute || b != 0 {
		t.Errorf("the longest wait of the last step: %s, then %s", a, b)
	}

	// What somebody else remembered fills the gap, and never makes a number smaller.
	between := Point{Start: noon.Add(10 * time.Minute), VMs: 7}
	h.Add(noon.Add(35*time.Minute), []Point{{Start: noon.Add(-48 * time.Hour), VMs: 9}, {Start: noon, VMs: 1, Running: 6}, between})
	first.Running = 6
	if got := h.Points(); !reflect.DeepEqual(got, []Point{first, between, last}) {
		t.Errorf("got %+v", got)
	}

	see(&h, noon.Add(Remembered+10*time.Minute), 0, 0)
	if got := h.Points(); len(got) != 3 || got[0].Start != between.Start {
		t.Errorf("after a day: %+v", got)
	}
	h.Start(noon.Add(Remembered+19*time.Minute), Start{noon.Add(Remembered), 0})
	if got := h.Starts(); len(got) != 1 || got[0].Waited != 0 {
		t.Errorf("after a day: %+v", got)
	}
}
