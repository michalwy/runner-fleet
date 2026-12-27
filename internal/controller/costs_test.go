package controller_test

import (
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// TestCosts follows the costs of VMs that end before a restart, and what of them is known after it.
func TestCosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.byCost()
		f.world.Google.Prices = func(string, string) float64 { return 0.08 } // and 0.02 for the rest
		f.world.AWS.Prices = func(string, string) float64 { return 0.5 }
		stop := f.start()
		prices := map[string]status.VMPrice{}
		look := func(minutes int) status.Fleet {
			for range minutes {
				time.Sleep(time.Minute)
				for _, v := range f.status().VMs {
					prices[v.Name] = status.VMPrice{VM: v.Name, USD: v.PriceNow, Slots: v.Slots}
				}
			}
			return f.status()
		}
		near := func(what string, got, want, by float64) {
			t.Helper()
			if math.Abs(got-want) > by {
				t.Errorf("%s: %.4f, want %.4f", what, got, want)
			}
		}
		look(1)
		f.queue(1, 2*time.Hour)
		s := look(60)
		if len(s.VMs) != 1 || len(s.Current) != 1 {
			t.Fatalf("%d VMs, jobs %+v", len(s.VMs), s.Current)
		}
		slots := float64(s.VMs[0].Slots)
		near("price", s.VMs[0].PriceNow, 0.1, 1e-9)
		near("the job so far", s.Current[0].Cost, 0.1/slots, 0.01/slots)
		if v := s.VMs[0]; v.Unused == nil {
			t.Error("the unused part of a VM is not known")
		} else {
			near("the VM so far", v.Cost, 0.1*s.Now.Sub(v.Created).Hours(), 1e-9)
			near("its unused part", *v.Unused, v.Cost-s.Current[0].Cost, 1e-9)
		}
		s = look(180)
		sum := s.Costs.Sum()
		near("a VM", sum.USD, 0.1*s.VMHours, 1e-6)
		near("a job", s.Ended[0].Cost, 0.2/slots, 0.001)
		near("its repository", s.Queues[0].Cost, s.Ended[0].Cost, 1e-6)
		near("on average", s.Queues[0].Day.Cost, s.Ended[0].Cost, 1e-6)
		near("used and unused", sum.Jobs+sum.Empty+sum.Idle, sum.USD, 1e-6)
		if len(s.VMs) > 0 || sum.Unpriced != 0 || sum.Idle <= 0 || s.Costs.Clouds[0].Cloud != "google" {
			t.Errorf("%d VMs, costs %+v", len(s.VMs), s.Costs.Clouds)
		}
		// The counters are added up in steps, and not from the same times.
		for _, c := range s.Clouds {
			if c.Name == "google" {
				near("counter of the VMs", c.Cost, sum.USD, 0.002)
			}
		}
		near("counter of the jobs", s.Queues[0].Totals.Cost, s.Ended[0].Cost, 0.002)

		_ = stop()
		stop = f.start()
		time.Sleep(10 * time.Minute)
		after := f.status()
		if got := after.Costs.Sum(); got.USD != 0 || math.Abs(got.Unpriced-s.VMHours) > 0.05 || after.Ended[0].Cost != 0 {
			t.Errorf("nobody remembers the prices: %+v", got)
		}
		var all []status.VMPrice
		for _, p := range prices {
			all = append(all, p)
		}
		f.remember(nil, all...)
		after = f.status()
		got := after.Costs.Sum()
		near("the VM after a restart", got.USD, sum.USD, 0.003)
		near("its job", after.Ended[0].Cost, s.Ended[0].Cost, 0.001)
		near("its unused part", got.Unused(), sum.Unused(), 0.02)
		if got.Unpriced != 0 || after.Queues[0].Totals.Cost != 0 {
			t.Errorf("after the restart: %+v, counter %g", got, after.Queues[0].Totals.Cost)
		}

		// A VM that lives through a restart has its price again.
		f.queue(1, time.Hour)
		time.Sleep(30 * time.Minute)
		_ = stop()
		f.start()
		time.Sleep(10 * time.Minute)
		if s := f.status(); len(s.VMs) != 1 || math.Abs(s.VMs[0].PriceNow-0.1) > 1e-9 || s.Current[0].Cost <= 0 {
			t.Errorf("VMs %+v, jobs %+v", s.VMs, s.Current)
		}
		f.succeeded(f.check(2, 2*time.Hour))
	})
}
