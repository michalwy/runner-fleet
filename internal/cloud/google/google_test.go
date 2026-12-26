package google_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func provider(w *pretend.World, fleet string) *google.Google {
	return google.New(google.Settings{
		Fleet: fleet, Project: "my-ci-project", Subnet: "ci", DiskGB: 50, Zones: []string{"europe-west1-b"},
		Image: "projects/my-ci-project/global/images/family/runner-fleet",
	}, w.URL+"/compute/v1", w.Client, w.Tokens())
}

func spec(name string) cloud.Spec {
	return cloud.Spec{
		Name: name, Profile: "fleet", MaxRunTime: 2 * time.Hour, Orders: cloud.Orders{Seq: 1, Limits: cloud.JobLimits{Memory: 6 << 30, DockerMemory: 4 << 30}},
		Machine: cloud.Machine{Type: "n4d-standard-4", Zone: "europe-west1-b", Spot: true, DiskType: "hyperdisk-balanced"},
	}
}

func TestLifeOfAVM(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		g, ctx := provider(w, "example"), t.Context()
		s := spec("example-1")
		s.Variant = "cheap"
		if err := g.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
		if err := provider(w, "other").Create(ctx, spec("other-1")); err != nil {
			t.Fatal(err)
		}
		vms, err := g.List(ctx)
		if err != nil || len(vms) != 1 {
			t.Fatalf("want only the VM of this fleet, got %+v, %v", vms, err)
		}
		vm := vms[0]
		if vm.Ref != (cloud.Ref{Zone: "europe-west1-b", Name: "example-1"}) || vm.Profile != "fleet" || vm.Variant != "cheap" || vm.Type != "n4d-standard-4" || !vm.Spot || vm.Stopped || vm.Orders.Seq != 1 {
			t.Errorf("read wrongly: %+v", vm)
		}

		orders := cloud.Orders{Seq: 2, Limits: cloud.JobLimits{Memory: 6 << 30, DockerMemory: 4 << 30}, Runners: []cloud.Runner{{Name: "example-1-a", ID: 5, Config: "abc", Started: time.Now().UTC()}}}
		if err := g.Send(ctx, vm.Ref, orders); err != nil {
			t.Fatal(err)
		}
		if vms, err = g.List(ctx); err != nil || !reflect.DeepEqual(vms[0].Orders, orders) {
			t.Errorf("orders came back as %+v, %v", vms, err)
		}
		if r, err := g.Report(ctx, vm.Ref); r != nil || err != nil {
			t.Errorf("a report that nobody wrote: %+v, %v", r, err)
		}

		if err := g.Delete(ctx, vm.Ref); err != nil {
			t.Fatal(err)
		}
		if vms, err = g.List(ctx); err != nil || len(vms) != 1 || !vms[0].Stopped {
			t.Errorf("while it is deleted: %+v, %v", vms, err)
		}
		time.Sleep(time.Minute)
		if vms, err = g.List(ctx); err != nil || len(vms) != 0 {
			t.Errorf("after the deletion: %+v, %v", vms, err)
		}
		if err := g.Delete(ctx, vm.Ref); err != nil {
			t.Errorf("deleting it again: %v", err)
		}
		if err := g.Send(ctx, vm.Ref, orders); !errors.Is(err, cloud.ErrNotFound) {
			t.Errorf("orders for a VM that is gone: %v", err)
		}
	})
}

// TestRequest checks what protects the owner of the project: no identity, no keys, and an end that does not depend on us.
func TestRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		if err := provider(w, "example").Create(t.Context(), spec("example-1")); err != nil {
			t.Fatal(err)
		}
		m := w.Google.All()[0]
		if _, ok := m.Body["serviceAccounts"]; ok {
			t.Error("the VM has a cloud identity")
		}
		schedule := m.Body["scheduling"].(map[string]any)
		if !m.Spot || schedule["instanceTerminationAction"] != "DELETE" || schedule["automaticRestart"] != false {
			t.Errorf("scheduling: %v", schedule)
		}
		network := m.Body["networkInterfaces"].([]any)[0].(map[string]any)
		if network["subnetwork"] != "projects/my-ci-project/regions/europe-west1/subnetworks/ci" {
			t.Errorf("network: %v", network)
		}
		time.Sleep(2*time.Hour + time.Minute)
		if vms := w.Google.VMs(); len(vms) > 0 {
			t.Errorf("still there after the maximum run time: %v", vms)
		}
	})
}

// TestRegions has VMs of one fleet on two continents.
func TestRegions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		g := google.New(google.Settings{
			Fleet: "example", Project: "my-ci-project", Subnet: "ci", DiskGB: 50, Zones: []string{"europe-west1-b", "us-central1-a"},
			Image: "projects/my-ci-project/global/images/family/runner-fleet",
		}, w.URL+"/compute/v1", w.Client, w.Tokens())
		far := spec("example-2")
		far.Machine.Zone = "us-central1-a"
		for _, s := range []cloud.Spec{spec("example-1"), far} {
			if err := g.Create(t.Context(), s); err != nil {
				t.Fatal(err)
			}
		}
		network := w.Google.All()[1].Body["networkInterfaces"].([]any)[0].(map[string]any)
		if network["subnetwork"] != "projects/my-ci-project/regions/us-central1/subnetworks/ci" {
			t.Errorf("network: %v", network)
		}
		vms, err := g.List(t.Context())
		if err != nil || len(vms) != 2 {
			t.Fatalf("want both, got %+v, %v", vms, err)
		}
		for _, vm := range vms {
			if err := g.Delete(t.Context(), vm.Ref); err != nil {
				t.Errorf("delete %s: %v", vm.Name, err)
			}
		}
		time.Sleep(time.Minute)
		if left := w.Google.VMs(); len(left) > 0 {
			t.Errorf("still there: %v", left)
		}
	})
}

func TestNoCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		w.Google.Full = func(string, string, bool) bool { return true }
		err := provider(w, "example").Create(t.Context(), spec("example-1"))
		if !errors.Is(err, cloud.ErrNoCapacity) || !strings.Contains(err.Error(), "EXHAUSTED") {
			t.Errorf("got %v", err)
		}
	})
}

func TestTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		g, ctx := provider(w, "example"), t.Context()
		for _, name := range []string{"example-old", "example-new", "example-deleted"} {
			if err := g.Create(ctx, spec(name)); err != nil {
				t.Fatal(err)
			}
		}
		all := w.Google.All()
		all[0].Vanish()
		time.Sleep(time.Hour)
		since := time.Now()
		all[1].Preempt()
		if err := g.Delete(ctx, cloud.Ref{Zone: "europe-west1-b", Name: "example-deleted"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		taken, err := g.Taken(ctx, since)
		if at, ok := taken["example-new"]; err != nil || len(taken) != 1 || !ok || !at.Equal(since) {
			t.Errorf("got %v, %v", taken, err)
		}
		w.Google.Secretive = true
		if _, err := g.Taken(ctx, since); !errors.Is(err, cloud.ErrForbidden) {
			t.Errorf("without the permission: %v", err)
		}
	})
}

func TestZoneThatDoesNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		g := provider(w, "example")
		w.Google.Silent = "asia-east1-a"
		if _, err := g.List(t.Context()); err != nil {
			t.Errorf("a zone that the fleet does not use: %v", err)
		}
		// Its VMs must not look as if they were gone.
		w.Google.Silent = "europe-west1-b"
		if _, err := g.List(t.Context()); err == nil || !strings.Contains(err.Error(), "europe-west1-b") {
			t.Errorf("a zone of the fleet: %v", err)
		}
	})
}
