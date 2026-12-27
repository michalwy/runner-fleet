package verda_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/bucket"
	"github.com/michalwy/runner-fleet/internal/cloud/verda"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func provider(w *pretend.World, change ...func(*verda.Settings)) *verda.Verda {
	s := verda.Settings{Fleet: "example", Image: "24.04.base", Bundle: "runner-fleet/bundle", DiskGB: 50, MaxRunTime: 18 * time.Hour}
	for _, c := range change {
		c(&s)
	}
	b := &bucket.Bucket{S3: w.VerdaBucket(nil), Name: "my-ci-mailbox", Fleet: s.Fleet}
	return verda.New(s, w.URL+"/verda/v1", w.Client, w.VerdaSecret, b, slog.New(slog.DiscardHandler))
}

func guarded(s *verda.Settings) { s.GuardWithin = time.Hour }

func spec(name string) cloud.Spec {
	return cloud.Spec{
		Name: name, Profile: "fleet", MaxRunTime: 2 * time.Hour, Orders: cloud.Orders{Limits: cloud.JobLimits{Memory: 6 << 30}},
		Machine: cloud.Machine{Cloud: "verda", Type: "CPU-TURIN.4V.16G", Zone: "FIN-03", Spot: true, DiskType: "NVMe"},
	}
}

func create(t *testing.T, v *verda.Verda, s cloud.Spec) cloud.Ref {
	t.Helper()
	if err := v.Create(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	return cloud.Ref{Zone: s.Machine.Zone, Name: s.Name}
}

func list(t *testing.T, v *verda.Verda) []cloud.VM {
	t.Helper()
	vms, err := v.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return vms
}

func faultless(t *testing.T, w *pretend.World) {
	t.Helper()
	if len(w.Verda.Faults) > 0 {
		t.Errorf("faults: %v", w.Verda.Faults)
	}
}

func use(t *testing.T, w *pretend.World, method, link, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, link, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	reply, err := w.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Body.Close()
	b, _ := io.ReadAll(reply.Body)
	return reply.StatusCode, string(b)
}

func TestLifeOfAVM(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v, ctx := provider(w), t.Context()
		s := spec("example-1")
		s.Variant = "cheap"
		vm := create(t, v, s)
		create(t, provider(w, func(s *verda.Settings) { s.Fleet = "other" }), spec("other-1"))
		vms := list(t, v)
		if len(vms) != 1 || vms[0].Ref != vm || vms[0].Profile != "fleet" || vms[0].Variant != "cheap" || !vms[0].Spot || vms[0].Stopped || vms[0].Type != "CPU-TURIN.4V.16G" ||
			vms[0].Orders.Limits.Memory != 6<<30 {
			t.Fatalf("listed %+v", vms)
		}

		// What the VM can do with its links, and what it cannot.
		m := w.Verda.All()[0]
		links := m.ReadLinks()
		if err := v.Send(ctx, vm, cloud.Orders{Seq: 7}); err != nil {
			t.Fatal(err)
		}
		if code, body := use(t, w, http.MethodGet, links["orders"], ""); code != 200 || !strings.Contains(body, `"seq":7`) {
			t.Errorf("orders: %d %s", code, body)
		}
		if r, err := v.Report(ctx, vm); err != nil || r != nil {
			t.Errorf("a report before there is one: %v, %v", r, err)
		}
		if code, _ := use(t, w, http.MethodPut, links["report"], `{"seq":7}`); code != 200 {
			t.Errorf("report: %d", code)
		}
		if r, err := v.Report(ctx, vm); err != nil || r == nil || r.Seq != 7 {
			t.Errorf("report %+v, %v", r, err)
		}
		faultless(t, w)
		for what, link := range map[string][2]string{
			"write orders":         {http.MethodPut, links["orders"]},
			"read the report":      {http.MethodGet, links["report"]},
			"read the other's":     {http.MethodGet, strings.Replace(links["orders"], "example/mail/example-1", "other/mail/other-1", 1)},
			"write another object": {http.MethodPut, strings.Replace(links["report"], "report.json", "orders.json", 1)},
			"use it for longer":    {http.MethodGet, strings.Replace(links["orders"], "X-Amz-Expires=10800", "X-Amz-Expires=604800", 1)},
		} {
			if code, _ := use(t, w, link[0], link[1], ""); code != 403 {
				t.Errorf("a VM can %s: %d", what, code)
			}
		}
		w.Verda.Faults = nil

		if err := v.Delete(ctx, vm); err != nil {
			t.Fatal(err)
		}
		if vms := list(t, v); len(vms) != 1 || !vms[0].Stopped {
			t.Errorf("while it is deleted: %+v", vms)
		}
		time.Sleep(time.Minute)
		if vms := list(t, v); len(vms) != 0 {
			t.Errorf("still there: %+v", vms)
		}
		if err := v.Delete(ctx, vm); err != nil {
			t.Errorf("deleted twice: %v", err)
		}
		if disks := w.Verda.Disks(); len(disks) != 1 || disks[0] != "other-1 attached" {
			t.Errorf("disks %v", disks)
		}
		taken, err := v.Taken(ctx, time.Now().Add(-time.Hour))
		lives, _, other := provider(w).Lives(ctx)
		if life := lives["example-1"]; err != nil || other != nil || len(taken) != 0 || life.From.IsZero() || life.Until.Sub(life.From) < time.Minute {
			t.Errorf("taken %v, lives %v, %v", taken, lives, errors.Join(err, other))
		}
		if slices.Contains(w.Verda.Objects(), "example/mail/example-1/orders.json") {
			t.Error("the configurations of the runners are still in the bucket")
		}
		// After the end of the links nobody can use them.
		time.Sleep(3 * time.Hour)
		if code, _ := use(t, w, http.MethodPut, links["report"], ""); code != 403 {
			t.Errorf("the link works after its end: %d", code)
		}
		w.Verda.Faults = nil
	})
}

// TestTaken: Verda takes VMs back without a word. A deletion by us or by the guard is something else.
// TestLocations: a fleet may use several, and everything finds its VMs in all of them.
func TestLocations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v := provider(w)
		w.Verda.Full = func(location, _ string, _ bool) bool { return location == "FIN-03" }
		if err := v.Create(t.Context(), spec("example-1")); !errors.Is(err, cloud.ErrNoCapacity) {
			t.Errorf("not in stock: %v", err)
		}
		var refs []cloud.Ref
		for _, name := range []string{"example-2", "example-3"} {
			s := spec(name)
			s.Machine.Zone = "us-southwest-1"
			refs = append(refs, create(t, v, s))
		}
		if vms := list(t, v); len(vms) != 2 || vms[0].Zone != "us-southwest-1" {
			t.Errorf("listed %+v", vms)
		}
		if err := v.Delete(t.Context(), refs[0]); err != nil {
			t.Error(err)
		}
		time.Sleep(4 * time.Hour) // past the end of the other one
		if err := provider(w).Guard(t.Context()); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		if a, b := w.Verda.VMs(), w.Verda.Disks(); len(a)+len(b) > 0 {
			t.Errorf("left: %v, %v", a, b)
		}
		faultless(t, w)
	})
}

// TestSSHKey: Verda wants a key, so the fleet makes one, once.
func TestSSHKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v := provider(w)
		var both sync.WaitGroup
		for _, name := range []string{"example-1", "example-2"} {
			both.Go(func() { create(t, v, spec(name)) })
		}
		both.Wait()
		create(t, provider(w), spec("example-3")) // a later controller
		if got := w.Verda.SSHKeys(); !slices.Equal(got, []string{"runner-fleet-example"}) {
			t.Errorf("keys %v", got)
		}
		if script, _ := w.Verda.All()[0].Body["startup_script"].(string); !strings.Contains(script, "authorized_keys") {
			t.Error("the VM keeps the key")
		}
		w.Verda.RemoveSSHKeys() // by hand
		if err := v.Create(t.Context(), spec("example-4")); !errors.Is(err, cloud.ErrNotCreated) {
			t.Errorf("without the key: %v", err)
		}
		create(t, v, spec("example-5"))
		faultless(t, w)
	})
}

func TestTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v, ctx := provider(w), t.Context()
		create(t, v, spec("example-1"))
		create(t, v, spec("example-2"))
		create(t, v, spec("example-3"))
		list(t, v)
		seen := time.Now()
		time.Sleep(30 * time.Second)
		w.Verda.All()[0].Vanish()
		time.Sleep(time.Second)
		list(t, v)
		check := func(v *verda.Verda, names ...string) {
			t.Helper()
			taken, err := v.Taken(ctx, seen.Add(-time.Hour))
			if got := slices.Sorted(maps.Keys(taken)); err != nil || !slices.Equal(got, names) {
				t.Errorf("taken %v, %v; want %v", got, err, names)
			}
			for vm, at := range taken {
				if at.After(seen.Add(5*time.Minute)) || at.Before(seen.Add(-time.Second)) {
					t.Errorf("%s was taken at %s, last seen %s", vm, at, seen)
				}
			}
		}
		check(v, "example-1")

		// While no controller runs one more is taken, and the guard ends the third.
		time.Sleep(time.Minute)
		list(t, v)
		w.Verda.All()[1].Vanish()
		time.Sleep(3 * time.Hour) // the end of the third
		if err := provider(w).Guard(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		next := provider(w)
		list(t, next)
		check(next, "example-1", "example-2")
		if n := w.Verda.VMs(); len(n) != 0 {
			t.Errorf("VMs left: %v", n)
		}
		faultless(t, w)
	})
}

// TestGuard looks at everything that can be left over, and at what must stay.
func TestGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v, ctx := provider(w), t.Context()
		create(t, v, spec("example-1"))
		long := spec("example-2")
		long.MaxRunTime = 10 * time.Hour
		create(t, v, long)
		create(t, provider(w, func(s *verda.Settings) { s.Fleet = "other" }), spec("other-1"))
		w.Verda.AddDisk("example-old", "detached", "example", time.Now())
		w.Verda.AddDisk("example-older", "deleted", "example", time.Now())
		w.Verda.AddDisk("other-old", "detached", "other", time.Now())
		guard := func(vms, disks int) {
			t.Helper()
			if err := provider(w).Guard(ctx); err != nil {
				t.Error(err)
			}
			time.Sleep(time.Minute)
			if a, b := w.Verda.VMs(), w.Verda.Disks(); len(a) != vms || len(b) != disks {
				t.Errorf("%d VMs, want %d: %v; %d disks, want %d: %v", len(a), vms, a, len(b), disks, b)
			}
		}
		guard(3, 6) // all are too young to be left over
		time.Sleep(15 * time.Minute)
		guard(3, 4)
		w.Verda.All()[1].Shutdown() // it still costs
		guard(2, 3)
		time.Sleep(2 * time.Hour)
		guard(1, 2) // example-1 is past its end; the other fleet is none of our business
		faultless(t, w)

		// Without a readable end the age counts.
		long = spec("example-3")
		long.MaxRunTime = 30 * time.Hour
		create(t, v, long)
		for _, m := range w.Verda.All() {
			for _, tag := range m.Body["tags"].([]any) {
				if one := tag.(map[string]any); one["key"] == "runner-fleet-end" {
					one["value"] = "soon"
				}
			}
		}
		time.Sleep(17 * time.Hour)
		guard(2, 3)
		time.Sleep(time.Hour)
		guard(1, 2)
	})
}

// TestGuardGoesOn: one thing that cannot be deleted does not keep the others, but then there is no sign for the controller.
func TestGuardGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck := false
		w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
			if stuck && r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/verda/v1/volumes/") || stuck && strings.HasPrefix(r.URL.Path, "/verda/s3/") {
				return pretend.Refused
			}
			return pretend.None
		})
		v := provider(w)
		create(t, v, spec("example-1"))
		w.Verda.AddDisk("example-old", "detached", "example", time.Now())
		time.Sleep(3 * time.Hour)
		stuck = true
		if err := v.Guard(t.Context()); err == nil || !strings.Contains(err.Error(), "example-old") {
			t.Errorf("the failure is not reported: %v", err)
		}
		time.Sleep(time.Minute)
		if n := w.Verda.VMs(); len(n) != 0 {
			t.Errorf("the VM is still there, although only the bucket and the disk do not work: %v", n)
		}
		if slices.Contains(w.Verda.Objects(), "example/guard.json") {
			t.Error("a guard that failed has left its sign")
		}
	})
}

// TestControllerCleansToo: the controller finds a disk that a dead controller has left, and an instance past its end.
func TestControllerCleansToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		create(t, provider(w), spec("example-1"))
		w.Verda.AddDisk("example-old", "detached", "example", time.Now())
		time.Sleep(3 * time.Hour)
		list(t, provider(w))
		time.Sleep(time.Minute)
		if a, b := w.Verda.VMs(), w.Verda.Disks(); len(a)+len(b) > 0 {
			t.Errorf("left: %v, %v", a, b)
		}
		faultless(t, w)
	})
}

func TestGuardIsNeeded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v := provider(w, guarded)
		refused := func(why string) {
			t.Helper()
			err := v.Create(t.Context(), spec("example-0"))
			if !errors.Is(err, cloud.ErrNotCreated) || !strings.Contains(err.Error(), why) {
				t.Errorf("want %q, got %v", why, err)
			}
		}
		refused("never run")
		if err := provider(w).Guard(t.Context()); err != nil {
			t.Fatal(err)
		}
		create(t, v, spec("example-1"))
		time.Sleep(59 * time.Minute)
		create(t, v, spec("example-2"))
		time.Sleep(2 * time.Minute)
		refused("ran last 1h")
		if n := len(w.Verda.All()); n != 2 {
			t.Errorf("%d VMs, want 2", n)
		}
	})
}

func TestBalance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		careful := func(s *verda.Settings) { s.MinBalance = 10 }
		v := provider(w, careful)
		create(t, v, spec("example-1"))
		w.Verda.Balance = 9.5
		time.Sleep(2 * time.Minute)
		if err := v.Create(t.Context(), spec("example-2")); !errors.Is(err, cloud.ErrNotCreated) || !strings.Contains(err.Error(), "min_balance") {
			t.Errorf("created with too little money: %v", err)
		}
		if err := provider(w, careful).Guard(t.Context()); err == nil || !strings.Contains(err.Error(), "min_balance") {
			t.Errorf("the guard does not say it: %v", err)
		}
		if !slices.Contains(w.Verda.Objects(), "example/guard.json") {
			t.Error("the guard did its work and must leave its sign")
		}
	})
}

// TestNoCapacity: the stock says no, or somebody else was faster.
func TestNoCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v := provider(w)
		w.Verda.Full = func(string, string, bool) bool { return true }
		if err := v.Create(t.Context(), spec("example-1")); !errors.Is(err, cloud.ErrNoCapacity) || !errors.Is(err, cloud.ErrNotCreated) {
			t.Errorf("not in stock: %v", err)
		}
		w.Verda.Full = nil
		w.Verda.Taken = func(string, string, bool) bool { return true }
		for range 2 { // 429 and 503
			if err := v.Create(t.Context(), spec("example-1")); !errors.Is(err, cloud.ErrNoCapacity) {
				t.Errorf("somebody else was faster: %v", err)
			}
		}
	})
}

// TestLostAnswer: the VM exists although the order failed. It is found by its name, also by another program.
func TestLostAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
			if r.Method == http.MethodPost && r.URL.Path == "/verda/v1/instances" {
				return pretend.AnswerLost
			}
			return pretend.None
		})
		v := provider(w)
		if err := v.Create(t.Context(), spec("example-1")); err == nil || errors.Is(err, cloud.ErrNotCreated) {
			t.Errorf("it may exist: %v", err)
		}
		if n := len(w.Verda.All()); n != 1 {
			t.Fatalf("%d VMs", n)
		}
		if err := provider(w).Delete(t.Context(), cloud.Ref{Zone: "FIN-03", Name: "example-1"}); err != nil {
			t.Error(err)
		}
		time.Sleep(20 * time.Minute)
		list(t, v) // the disk was not known yet when the VM was deleted, so it went to the trash
		if a, b := w.Verda.VMs(), w.Verda.Disks(); len(a)+len(b) > 0 {
			t.Errorf("left: %v, %v", a, b)
		}
	})
}

// TestLateAfterAFailure: a VM whose creation failed for the controller may be missing in the first lists. They are not believed, because the
// controller would create another one in its place.
func TestLateAfterAFailure(t *testing.T) {
	for name, c := range map[string]struct {
		method string
		how    pretend.Trouble
		exists bool
	}{
		"the answer is lost":     {http.MethodPost, pretend.AnswerLost, true},
		"the order is lost":      {http.MethodPost, pretend.Refused, false},
		"it cannot be asked for": {http.MethodGet, pretend.Refused, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				trouble := true
				w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
					if trouble && r.Method == c.method && strings.HasPrefix(r.URL.Path, "/verda/v1/instances") {
						return c.how
					}
					return pretend.None
				})
				w.Verda.Late = 20 * time.Second
				v := provider(w)
				if err := v.Create(t.Context(), spec("example-1")); err == nil || errors.Is(err, cloud.ErrNotCreated) {
					t.Fatalf("it may exist: %v", err)
				}
				trouble = false
				time.Sleep(10 * time.Second)
				if vms, err := v.List(t.Context()); err == nil {
					t.Errorf("a list without it was believed: %v", vms)
				}
				time.Sleep(20 * time.Second)
				if c.exists {
					if vms := list(t, v); len(vms) != 1 {
						t.Errorf("listed %+v", vms)
					}
					if err := v.Delete(t.Context(), cloud.Ref{Zone: "FIN-03", Name: "example-1"}); err != nil {
						t.Error(err)
					}
					time.Sleep(time.Minute)
				} else {
					time.Sleep(2 * time.Minute)
				}
				if vms := list(t, v); len(vms) != 0 {
					t.Errorf("listed %+v", vms)
				}
			})
		})
	}
}

// TestIncompleteList: an instance that exists but is missing in the list is not one that was taken back.
func TestIncompleteList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v := provider(w)
		create(t, v, spec("example-1"))
		list(t, v)
		w.Verda.Late = 24 * time.Hour
		time.Sleep(time.Minute)
		if vms, err := v.List(t.Context()); err == nil {
			t.Errorf("a list without it was believed: %v", vms)
		}
		w.Verda.Late = 0
		if vms := list(t, v); len(vms) != 1 {
			t.Errorf("listed %+v", vms)
		}
		if taken, err := v.Taken(t.Context(), time.Time{}); err != nil || len(taken) != 0 {
			t.Errorf("taken %v, %v", taken, err)
		}
	})
}

func TestToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		v := provider(w)
		list(t, v)
		time.Sleep(5 * time.Hour) // each token is valid for one
		list(t, v)
		wrong := verda.New(verda.Settings{Fleet: "example"}, w.URL+"/verda/v1", w.Client, func() (string, string, error) { return "client", "very-secret", nil },
			&bucket.Bucket{S3: w.VerdaBucket(nil), Name: "my-ci-mailbox", Fleet: "example"}, slog.New(slog.DiscardHandler))
		if _, err := wrong.List(t.Context()); !errors.Is(err, cloud.ErrForbidden) || strings.Contains(err.Error(), "very-secret") {
			t.Errorf("with a wrong secret: %v", err)
		}
	})
}

func TestPrices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		w.Verda.Prices = func(kind string) float64 {
			return map[string]float64{"CPU-TURIN.4V.16G": 0.05, "CPU-TURIN.8V.32G": 0.09}[kind]
		}
		small, large, unknown := cloud.Kind{Type: "CPU-TURIN.4V.16G", Zone: "FIN-03"}, cloud.Kind{Type: "CPU-TURIN.8V.32G", Zone: "FIN-01"}, cloud.Kind{Type: "CPU-TURIN.1V.1G", Zone: "FIN-01"}
		prices, err := provider(w).SpotPrices(t.Context(), []cloud.Kind{small, large, unknown})
		if prices[small] != (cloud.Price{USD: 0.05}) || prices[large] != (cloud.Price{USD: 0.09}) || len(prices) != 2 || err == nil || !strings.Contains(err.Error(), "CPU-TURIN.1V.1G") {
			t.Errorf("prices %v, %v", prices, err)
		}
	})
}

func TestFiles(t *testing.T) {
	directory := t.TempDir()
	id, secret := filepath.Join(directory, "id"), filepath.Join(directory, "secret")
	read := verda.Files(id, secret)
	if _, _, err := read(); err == nil {
		t.Error("no error without files")
	}
	for file, text := range map[string]string{id: "client\n", secret: " hidden\n"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if a, b, err := read(); a != "client" || b != "hidden" || err != nil {
		t.Errorf("read %q, %q, %v", a, b, err)
	}
	if err := os.WriteFile(secret, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := read(); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty file: %v", err)
	}
}

// TestLog: a link is as good as a key, so none may get into the log or an error.
func TestLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broken := false
		w := pretend.NewWorld(t, func(*http.Request) pretend.Trouble {
			if broken {
				return pretend.Refused
			}
			return pretend.None
		})
		var out bytes.Buffer
		b := &bucket.Bucket{S3: w.VerdaBucket(nil), Name: "my-ci-mailbox", Fleet: "example"}
		v := verda.New(verda.Settings{Fleet: "example", Image: "24.04.base", Bundle: "runner-fleet/bundle", DiskGB: 50}, w.URL+"/verda/v1", w.Client, w.VerdaSecret, b, slog.New(slog.NewJSONHandler(&out, nil)))
		vm := create(t, v, spec("example-1"))
		broken = true
		ctx, stop := context.WithTimeout(t.Context(), time.Minute)
		defer stop()
		_, err := v.List(ctx)
		all, _ := json.Marshal([]string{out.String(), err.Error(), v.Delete(ctx, vm).Error(), v.Create(ctx, spec("example-2")).Error()})
		if strings.Contains(string(all), "Signature") || strings.Contains(string(all), "pretended") {
			t.Errorf("a secret: %s", all)
		}
	})
}
