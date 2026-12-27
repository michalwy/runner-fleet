package aws_test

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/aws"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func provider(w *pretend.World, change ...func(*aws.Settings)) *aws.AWS {
	s := aws.Settings{
		Fleet: "example", Bucket: "my-ci-mailbox", BucketRegion: "eu-central-1", Subnet: "ci", SecurityGroup: "ci", Image: "runner-fleet",
		InstanceProfile: "runner-fleet-vm", ScheduleRole: "arn:aws:iam::123456789012:role/runner-fleet-end", DiskGB: 50,
		Zones: []string{"eu-central-1a", "eu-west-1b"},
	}
	for _, c := range change {
		c(&s)
	}
	return aws.New(s, w.Keys(), w.Endpoint)
}

func spec(name string) cloud.Spec {
	return cloud.Spec{
		Name: name, Profile: "fleet", MaxRunTime: 2 * time.Hour, Orders: cloud.Orders{Limits: cloud.JobLimits{Memory: 6 << 30}},
		Machine: cloud.Machine{Cloud: "aws", Type: "m7a.xlarge", Zone: "eu-central-1a", Spot: true, DiskType: "gp3"},
	}
}

func TestLifeOfAVM(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		a, ctx := provider(w), t.Context()
		s := spec("example-1")
		s.Variant = "cheap"
		if err := a.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
		if err := provider(w, func(s *aws.Settings) { s.Fleet = "other" }).Create(ctx, spec("other-1")); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]string{
			"ImageId": "ami-new", "MetadataOptions.HttpTokens": "required", "MetadataOptions.HttpPutResponseHopLimit": "1",
			"MetadataOptions.InstanceMetadataTags": "enabled", "InstanceInitiatedShutdownBehavior": "terminate", "IamInstanceProfile.Name": "runner-fleet-vm",
			"BlockDeviceMapping.1.DeviceName": "/dev/sda1", "BlockDeviceMapping.1.Ebs.VolumeSize": "50", "BlockDeviceMapping.1.Ebs.VolumeType": "gp3",
			"BlockDeviceMapping.1.Ebs.DeleteOnTermination": "true", "InstanceMarketOptions.SpotOptions.SpotInstanceType": "one-time",
			"NetworkInterface.1.SecurityGroupId.1": "sg-1",
		} {
			if got := w.AWS.All()[0].Request.Get(key); got != want {
				t.Errorf("%s is %q, want %q", key, got, want)
			}
		}
		vms, err := a.List(ctx)
		if err != nil || len(vms) != 1 {
			t.Fatalf("want only the VM of this fleet, got %+v, %v", vms, err)
		}
		vm := vms[0]
		if vm.Ref != (cloud.Ref{Zone: "eu-central-1a", Name: "example-1"}) || vm.Profile != "fleet" || vm.Variant != "cheap" || vm.Type != "m7a.xlarge" ||
			!vm.Spot || vm.Stopped || vm.Orders.Limits.Memory != 6<<30 {
			t.Errorf("read wrongly: %+v", vm)
		}
		orders := cloud.Orders{Seq: 2, Limits: cloud.JobLimits{Memory: 6 << 30}, Runners: []cloud.Runner{{Name: "example-1-a", ID: 5, Config: "abc", Started: time.Now().UTC()}}}
		if err := a.Send(ctx, vm.Ref, orders); err != nil {
			t.Fatal(err)
		}
		next := provider(w) // after a restart
		if vms, err = next.List(ctx); err != nil || !reflect.DeepEqual(vms[0].Orders, orders) {
			t.Errorf("orders came back as %+v, %v", vms, err)
		}
		if r, err := next.Report(ctx, vm.Ref); r != nil || err != nil {
			t.Errorf("a report that nobody wrote: %+v, %v", r, err)
		}
		if err := next.Delete(ctx, vm.Ref); err != nil {
			t.Fatal(err)
		}
		if vms, err = next.List(ctx); err != nil || len(vms) != 1 || !vms[0].Stopped {
			t.Errorf("while it is deleted: %+v, %v", vms, err)
		}
		time.Sleep(time.Minute)
		if vms, err = next.List(ctx); err != nil || len(vms) != 0 {
			t.Errorf("after the deletion: %+v, %v", vms, err)
		}
		if err := next.Delete(ctx, vm.Ref); err != nil {
			t.Errorf("deleting it again: %v", err)
		}
		if err := next.Send(ctx, vm.Ref, orders); !errors.Is(err, cloud.ErrNotFound) {
			t.Errorf("orders for a VM that is gone: %v", err)
		}
		if slices.ContainsFunc(w.AWS.Objects(), func(k string) bool { return strings.HasPrefix(k, "example/") && strings.HasSuffix(k, "orders.json") }) {
			t.Errorf("the configurations of its runners are still there: %v", w.AWS.Objects())
		}
	})
}

// TestEndWithoutController: AWS ends a VM after its maximum run time.
func TestEndWithoutController(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		if err := provider(w).Create(t.Context(), spec("example-1")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Hour)
		if m := w.AWS.All()[0]; m.Gone.IsZero() || m.Gone.Sub(m.Created) > 2*time.Hour+2*time.Minute {
			t.Errorf("it lived until %s", m.Gone)
		}
	})
}

func TestNoCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		w.AWS.Full = func(string, string, bool) bool { return true }
		a := provider(w)
		for range 6 { // no room, or a used up quota
			if err := a.Create(t.Context(), spec("example-1")); !errors.Is(err, cloud.ErrNoCapacity) {
				t.Errorf("got %v", err)
			}
		}
		if err := a.Delete(t.Context(), cloud.Ref{Zone: "eu-central-1a", Name: "example-1"}); err != nil {
			t.Errorf("deleting what never was: %v", err)
		}
	})
}

func TestNamesThatDoNotExist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		for what, change := range map[string]func(*aws.Settings){
			"no image": func(s *aws.Settings) { s.Image = "other" }, "0 subnets": func(s *aws.Settings) { s.Subnet = "other" },
			"instance profile other": func(s *aws.Settings) { s.InstanceProfile = "other" },
		} {
			if err := provider(w, change).Create(t.Context(), spec("example-1")); err == nil || !strings.Contains(err.Error(), what) {
				t.Errorf("want %q, got %v", what, err)
			}
		}
		if n := len(w.AWS.All()); n > 0 {
			t.Errorf("%d VMs", n)
		}
	})
}

// TestListThatIsLate: EC2 may not list a new VM yet, which must not look as if it were gone.
func TestListThatIsLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		w.AWS.Late = 30 * time.Second
		a := provider(w)
		if err := a.Create(t.Context(), spec("example-1")); err != nil {
			t.Fatal(err)
		}
		if vms, err := a.List(t.Context()); err == nil {
			t.Errorf("a list without the new VM: %+v", vms)
		}
		time.Sleep(time.Minute)
		if vms, err := a.List(t.Context()); err != nil || len(vms) != 1 {
			t.Errorf("later: %+v, %v", vms, err)
		}
		w.AWS.Silent = "eu-west-1"
		if vms, err := a.List(t.Context()); err == nil {
			t.Errorf("a list without a whole region: %+v", vms)
		}
	})
}

// TestLateAfterAFailure: the same after a creation that failed when the VM existed already.
func TestLateAfterAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
			if strings.Contains(r.URL.Path, "/schedules/") {
				return pretend.Refused
			}
			return pretend.None
		})
		w.AWS.Late = 5 * time.Minute
		a := provider(w)
		if err := a.Create(t.Context(), spec("example-1")); err == nil || len(w.AWS.All()) != 1 {
			t.Fatalf("%d VMs, %v", len(w.AWS.All()), err)
		}
		time.Sleep(time.Second)
		if vms, err := a.List(t.Context()); err == nil {
			t.Errorf("a list without the VM: %+v", vms)
		}
	})
}

func TestPast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		a, ctx, began := provider(w), t.Context(), time.Now()
		for _, name := range []string{"example-1", "example-2", "example-3"} {
			if err := a.Create(ctx, spec(name)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := a.List(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Minute)
		all := w.AWS.All()
		all[0].Vanish()
		if err := a.Delete(ctx, cloud.Ref{Zone: all[1].Zone, Name: all[1].Name}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Minute)
		if _, err := provider(w).List(ctx); err != nil { // the controller was away when they ended
			t.Fatal(err)
		}
		time.Sleep(20 * time.Hour) // EC2 has forgotten them; the third one was ended by its schedule, and nobody saw it
		next := provider(w)
		taken, err := next.Taken(ctx, began)
		if err != nil || len(taken) != 1 || taken["example-1"].Sub(all[0].Gone.Add(-2*time.Minute)).Abs() > time.Second {
			t.Errorf("taken: %v, %v", taken, err)
		}
		if taken, err = next.Taken(ctx, time.Now().Add(-time.Hour)); err != nil || len(taken) != 0 {
			t.Errorf("taken in the last hour: %v, %v", taken, err)
		}
		lives, since, err := next.Lives(ctx)
		if err != nil || len(lives) != 3 || since.After(began) {
			t.Fatalf("lives: %v since %s, %v", lives, since, err)
		}
		for i, m := range all {
			life := lives[m.Name]
			if life.From.Sub(m.Created).Abs() > time.Second || i < 2 && life.Until.Sub(m.Gone).Abs() > time.Second || i == 2 && !life.Until.IsZero() {
				t.Errorf("%s lived %+v, want %s to %s", m.Name, life, m.Created, m.Gone)
			}
		}
	})
}

// TestUnfinished: a controller that ends in the middle of a creation leaves a VM that the next one does not use.
func TestUnfinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
			if strings.HasPrefix(r.URL.Path, "/aws/scheduler/") {
				return pretend.Refused
			}
			return pretend.None
		})
		if err := provider(w).Create(t.Context(), spec("example-1")); err == nil || !strings.Contains(err.Error(), "schedule") {
			t.Errorf("without a schedule: %v", err)
		}
		if vms, err := provider(w).List(t.Context()); err != nil || len(vms) != 1 || !vms[0].Stopped {
			t.Errorf("got %+v, %v", vms, err)
		}
		w.AWS.All()[0].Vanish()
	})
}
