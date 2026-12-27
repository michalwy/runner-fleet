package controller_test

import (
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

// byCost lets the profile fleet choose by cost. In the order of the configuration the first one is at Google in europe-west1-b.
func (f *fleet) byCost() {
	f.useAWS()
	f.profile("fleet", func(p *policy.Profile) { p.Choose = policy.Choose{By: policy.ByCost} })
	own := f.settings.Profiles["fleet"][""].Candidates
	for i := range own {
		own[i].JobTime = 1
	}
	own[3].Price = 0.5 // the ordinary one
	own[0].Extra = 0.02
}

// TestPrices follows the prices of two clouds.
func TestPrices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.byCost()
		var here atomic.Int64 // thousandths of a USD, at Google
		here.Store(90)
		f.world.Google.Prices = func(string, string) float64 { return float64(here.Load()) / 1000 }
		f.world.AWS.Prices = func(_, zone string) float64 {
			return map[string]float64{"eu-central-1a": 0.1, "eu-west-1b": 0.105}[zone]
		}
		stop := f.start()
		run := func(want string) {
			t.Helper()
			count := func() map[string]int {
				n := map[string]int{}
				for _, m := range f.machines() {
					n[m.Cloud]++
				}
				return n
			}
			before := count()
			f.queue(1, 2*time.Minute)
			time.Sleep(20 * time.Minute)
			before[want]++
			if after := count(); !maps.Equal(after, before) {
				t.Errorf("VMs by cloud: %v, want one more at %s: %v", after, want, before)
			}
		}
		// With what a VM costs besides, Google is dearer: 0.11.
		run("aws")
		p := f.status().Profiles[0].Variants[0]
		if len(p.Candidates) != 4 || p.Candidates[0].Zone != "eu-central-1a" || p.Candidates[0].Price != 0.1 || p.Candidates[0].PriceFrom.IsZero() ||
			p.Candidates[3].Price != 0.5 || !p.Candidates[3].PriceFrom.IsZero() || p.Candidates[2].Price < 0.1099 || p.Candidates[2].Tier != 3 {
			t.Errorf("candidates %+v", p.Candidates)
		}
		if a := p.Candidates[0]; !a.PriceSince.Before(a.PriceFrom) || !p.Candidates[3].PriceSince.IsZero() {
			t.Errorf("the first price was read %v and holds since %v", a.PriceFrom, a.PriceSince)
		}
		here.Store(50)
		time.Sleep(time.Hour)
		run("google")

		// The last price stays when it cannot be read any more.
		here.Store(0)
		time.Sleep(2 * time.Hour)
		if s := f.status(); len(s.PriceProblems) != 1 || s.PriceProblems[0].Cloud != "google" {
			t.Errorf("problems %+v", s.PriceProblems)
		}
		if old := time.Since(f.status().Profiles[0].Variants[0].Candidates[0].PriceFrom); old < 2*time.Hour {
			t.Errorf("the price of Google was read %v ago", old)
		}
		run("google")
		_ = stop()
		f.start() // it knows no price of Google now
		time.Sleep(time.Minute)
		f.queue(1, 5*time.Minute)
		time.Sleep(3 * time.Minute)
		s := f.status()
		if len(s.VMs) != 1 || s.VMs[0].Zone != "eu-central-1a" || s.VMs[0].Price != 0.1 || s.VMs[0].ChosenBy != "cost" || !strings.HasPrefix(s.VMs[0].Choice, "the lowest cost: 0.1000 USD") {
			t.Errorf("VMs %+v", s.VMs)
		}
		f.succeeded(f.check(4, time.Hour))
	})
}

// TestNoPrices: without the permissions the order of the configuration counts, and nothing stops.
func TestNoPrices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.byCost()
		own := f.settings.Profiles["fleet"][""].Candidates
		own[3].Price = 0
		f.start()
		f.queue(1, 5*time.Minute)
		time.Sleep(3 * time.Minute)
		s := f.status()
		if len(s.VMs) != 1 || s.VMs[0].Zone != "europe-west1-b" || s.VMs[0].Price != 0 || !strings.HasPrefix(s.VMs[0].Choice, "without a price, ") {
			t.Errorf("VMs %+v", s.VMs)
		} else if s.VMs[0].ChosenBy != "order" {
			t.Errorf("chosen by %q, but no price is known", s.VMs[0].ChosenBy)
		}
		if len(s.PriceProblems) != 2 || !strings.Contains(s.PriceProblems[0].Reason, "ec2:DescribeSpotPriceHistory") ||
			!strings.Contains(s.PriceProblems[1].Reason, "compute.advice.capacityHistory") {
			t.Errorf("problems %+v", s.PriceProblems)
		}
		f.succeeded(f.check(1, time.Hour))
	})
}

// TestPricesAfterTheKey: the key for AWS comes a little later than the controller. Its prices count as soon as it is there, and nobody is alarmed.
func TestPricesAfterTheKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.byCost()
		f.settings.Policy.MaxVMsIn = map[string]int{"google": 3, "aws": 2}
		f.world.Google.Prices = func(string, string) float64 { return 0.2 }
		f.world.AWS.Prices = func(string, string) float64 { return 0.1 }
		known := func() bool {
			return slices.ContainsFunc(f.status().Profiles[0].Variants[0].Candidates, func(c status.Candidate) bool { return c.Cloud == "aws" && c.Price == 0.1 })
		}
		calm := func() {
			t.Helper()
			if s := f.status(); len(s.PriceProblems) > 0 || s.Clouds[0].Problem != "" {
				t.Errorf("people are alarmed: %+v, %+v", s.PriceProblems, s.Clouds)
			}
		}
		f.takeKey("aws", true)
		f.start()
		time.Sleep(25 * time.Second)
		calm()
		f.takeKey("aws", false)
		time.Sleep(12 * time.Second)
		if calm(); !known() {
			t.Error("the prices are not known soon after the key is there")
		}
		// Much later it is missing for long. The prices are read as soon as the cloud answers again.
		f.takeKey("aws", true)
		time.Sleep(2 * time.Hour)
		if s := f.status(); len(s.PriceProblems) > 0 || s.Clouds[0].Problem == "" {
			t.Errorf("one line must say that AWS does not answer: %+v, %+v", s.PriceProblems, s.Clouds)
		}
		f.world.AWS.Prices = func(string, string) float64 { return 0.15 }
		f.takeKey("aws", false)
		time.Sleep(35 * time.Second)
		if calm(); f.status().Profiles[0].Variants[0].Candidates[0].Price != 0.15 {
			t.Error("the prices are not read again when the cloud answers")
		}
	})
}

// TestResting: the page tells which kinds of VMs are not used now, and the places of the others are those that count for the next VM.
func TestResting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.byCost()
		f.settings.Policy.MaxVMsIn = map[string]int{"google": 3, "aws": 1}
		f.world.Google.Prices = func(string, string) float64 { return 0.2 }
		f.world.AWS.Prices = func(string, string) float64 { return 0.1 }
		f.world.Google.Full = func(_, _ string, spot bool) bool { return spot }
		f.start()
		time.Sleep(time.Minute)
		look := func(when string, want map[string]int) (all []status.Candidate) {
			t.Helper()
			all = f.status().Profiles[0].Variants[0].Candidates
			for _, c := range all {
				name := c.Cloud
				if !c.Spot {
					name += ", ordinary"
				}
				if c.Place != want[name] || c.Resting() != (want[name] == 0) {
					t.Errorf("%s: %s in %s has place %d, resting %v, want %d", when, name, c.Zone, c.Place, c.Resting(), want[name])
				}
			}
			return all
		}
		look("at first", map[string]int{"aws": 1, "google": 2, "google, ordinary": 3})
		f.queue(2, 10*time.Minute)
		time.Sleep(5 * time.Second)
		f.queue(2, 10*time.Minute)
		time.Sleep(40 * time.Second)
		for _, c := range look("with one cloud at its limit, and no capacity for Spot VMs in the other", map[string]int{"google, ordinary": 1}) {
			if c.CloudFull != (c.Cloud == "aws") || (c.Reason != "") != (c.Cloud == "google" && c.Spot) {
				t.Errorf("%+v", c)
			}
		}
		f.succeeded(f.check(4, time.Hour))
		look("when all is over", map[string]int{"aws": 1, "google": 2, "google, ordinary": 3})
	})
}
