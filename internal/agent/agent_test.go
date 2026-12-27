package agent_test

import (
	"context"
	"log/slog"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/aws"
	"github.com/michalwy/runner-fleet/internal/cloud/bucket"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
	"github.com/michalwy/runner-fleet/internal/cloud/verda"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

// bench is one VM with the real agent. The test plays the controller.
type bench struct {
	t          *testing.T
	world      *pretend.World
	cloud      cloud.Provider
	aws        bool
	set        *github.ScaleSet
	vm         cloud.Ref
	machine    machine
	containers *pretend.Containers
	restart    func() // of the agent
	orders     cloud.Orders
}

// each runs a test on a VM of each cloud.
func each(t *testing.T, test func(*testing.T, *bench)) { of(t, test, "google", "aws", "verda") }

func of(t *testing.T, test func(*testing.T, *bench), clouds ...string) {
	for _, name := range clouds {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { test(t, newBench(t, name)) })
		})
	}
}

func newBench(t *testing.T, in string) *bench {
	b := &bench{t: t, aws: in == "aws", world: pretend.NewWorld(t, nil), vm: cloud.Ref{Zone: "europe-west1-b", Name: "example-1"}}
	w := b.world
	b.cloud = google.New(google.Settings{Fleet: "example", Project: "my-ci-project", Subnet: "ci"}, w.URL+"/compute/v1", w.Client, w.Tokens())
	kind := cloud.Machine{Type: "e2-standard-4", Zone: b.vm.Zone}
	switch in {
	case "aws":
		b.vm.Zone = "eu-central-1a"
		kind = cloud.Machine{Type: "m7a.xlarge", Zone: b.vm.Zone, Spot: true, DiskType: "gp3"}
		b.cloud = aws.New(aws.Settings{
			Fleet: "example", Bucket: "my-ci-mailbox", BucketRegion: "eu-central-1", Subnet: "ci", SecurityGroup: "ci", Image: "runner-fleet",
			InstanceProfile: "runner-fleet-vm", DiskGB: 50, Zones: []string{b.vm.Zone},
		}, w.Keys(), w.Endpoint)
	case "verda":
		b.vm.Zone = "FIN-03"
		kind = cloud.Machine{Type: "CPU-TURIN.4V.16G", Zone: b.vm.Zone, Spot: true, DiskType: "NVMe"}
		b.cloud = verda.New(verda.Settings{Fleet: "example", Image: "24.04.base", Bundle: "runner-fleet/bundle", DiskGB: 50}, w.URL+"/verda/v1", w.Client,
			w.VerdaSecret, &bucket.Bucket{S3: w.VerdaBucket(nil), Name: "my-ci-mailbox", Fleet: "example"}, slog.New(slog.DiscardHandler))
	}
	log := slog.New(slog.DiscardHandler)
	r, err := github.Open(t.Context(), github.Address{Web: w.URL, API: w.URL + "/api/v3"}, github.App{ID: 1, Key: pretend.AppKey()}, "example/app", w.Client, log)
	if err != nil {
		t.Fatal(err)
	}
	if b.set, err = r.ScaleSet(t.Context(), "fleet"); err != nil {
		t.Fatal(err)
	}
	b.set.SetCapacity(10)
	listening, stopListening := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = b.set.Listen(listening, func(github.Update) {}) }()

	booted := make(chan struct{})
	boot := func(vm context.Context, m machine, open func(context.Context) agent.Mailbox) {
		b.machine, b.containers = m, pretend.NewContainers(vm, w.GitHub)
		run := func() func() {
			ctx, cancel := context.WithCancel(vm)
			done := make(chan struct{})
			go func() {
				defer close(done)
				agent.New(open(ctx), b.containers, m.Shutdown, log).Run(ctx)
			}()
			return func() { cancel(); <-done }
		}
		stop := run()
		b.restart = func() { stop(); stop = run() }
		close(booted)
	}
	w.Google.Boot = func(vm context.Context, m *pretend.Machine) {
		boot(vm, m, func(context.Context) agent.Mailbox { return agent.NewGoogle(m.MetadataURL(w.URL), w.Client) })
	}
	w.AWS.Boot = func(vm context.Context, m *pretend.Instance) {
		boot(vm, m, func(ctx context.Context) agent.Mailbox {
			mailbox := agent.NewAWS(m.Client(w), w.Endpoint)
			_ = agent.Retry(ctx, log, "mailbox", func() error { return mailbox.Open(ctx) })
			return mailbox
		})
	}
	w.Verda.Boot = func(vm context.Context, m *pretend.Server) {
		boot(vm, unannounced{m}, func(context.Context) agent.Mailbox {
			mailbox, err := agent.NewLinks([]byte(m.Links), w.Client)
			if err != nil {
				t.Error(err)
			}
			return mailbox
		})
	}
	b.orders = cloud.Orders{Seq: 1, Limits: cloud.JobLimits{Memory: 1 << 30}}
	err = b.cloud.Create(t.Context(), cloud.Spec{
		Name: b.vm.Name, MaxRunTime: 10 * time.Hour, Orders: b.orders, Machine: kind,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-booted
	t.Cleanup(func() {
		stopListening()
		<-ended
		b.machine.Vanish()
		time.Sleep(time.Hour) // GitHub notices everything
		if len(b.world.AWS.Faults) > 0 {
			t.Errorf("faults: %v", b.world.AWS.Faults)
		}
	})
	return b
}

func (b *bench) add(name string) {
	b.t.Helper()
	id, config, err := b.set.NewRunner(b.t.Context(), name)
	if err != nil {
		b.t.Fatal(err)
	}
	b.orders.Runners = append(b.orders.Runners, cloud.Runner{Name: name, ID: id, Config: config})
}

func (b *bench) send() {
	b.t.Helper()
	b.orders.Seq++
	if err := b.cloud.Send(b.t.Context(), b.vm, b.orders); err != nil {
		b.t.Fatal(err)
	}
}

// expect waits a little and compares the report.
func (b *bench) expect(runners map[string]cloud.Status) cloud.Report {
	b.t.Helper()
	time.Sleep(10 * time.Second)
	r, err := b.cloud.Report(b.t.Context(), b.vm)
	if err != nil || r == nil {
		b.t.Fatalf("report: %+v, %v", r, err)
	}
	if r.Seq != b.orders.Seq || !maps.Equal(r.Runners, runners) {
		b.t.Fatalf("report %d with %v, want %d with %v", r.Seq, r.Runners, b.orders.Seq, runners)
	}
	return *r
}

// job is what GitHub says about the only job.
func (b *bench) job() pretend.Job { return b.world.GitHub.Jobs()[0] }

type machine interface {
	Vanish()
	Preempt()
	Shutdown()
}

// unannounced is a VM whose cloud gives no notice.
type unannounced struct{ *pretend.Server }

func (u unannounced) Preempt() { u.Vanish() }

type status = map[string]cloud.Status

func TestLifeOfARunner(t *testing.T) {
	each(t, func(t *testing.T, b *bench) {
		booted := b.expect(status{}).IdleSince
		b.add("a")
		b.add("b")
		b.send()
		b.expect(status{"a": cloud.Waiting, "b": cloud.Waiting})
		b.world.GitHub.Queue("test", "fleet", 5*time.Minute)
		time.Sleep(time.Second)
		job := b.job()
		if r := b.expect(status{job.Runner: cloud.Busy, other(job.Runner): cloud.Waiting}); !r.IdleSince.Equal(booted) {
			t.Errorf("idle since %s, want %s", r.IdleSince, booted)
		}
		time.Sleep(5 * time.Minute)
		if r := b.expect(status{job.Runner: cloud.Done, other(job.Runner): cloud.Waiting}); time.Since(r.IdleSince) > time.Minute {
			t.Errorf("idle since %s, it is %s", r.IdleSince, time.Now())
		}
		b.orders.Runners = nil
		b.send()
		b.expect(status{})
		if left, _ := b.containers.List(t.Context()); len(left) > 0 {
			t.Errorf("containers left: %v", left)
		}
	})
}

func other(name string) string { return map[string]string{"a": "b", "b": "a"}[name] }

func TestAgentRestarts(t *testing.T) {
	each(t, func(t *testing.T, b *bench) {
		b.world.GitHub.Queue("test", "fleet", 5*time.Minute)
		b.add("a")
		b.send()
		b.expect(status{"a": cloud.Busy})
		b.restart()
		b.expect(status{"a": cloud.Busy})
		time.Sleep(5 * time.Minute)
		b.expect(status{"a": cloud.Done})
		if job := b.job(); job.Result != "succeeded" {
			t.Errorf("the job %s", job.Result)
		}
		b.restart()
		b.expect(status{"a": cloud.Done}) // and not started again
	})
}

func TestPreemption(t *testing.T) {
	of(t, func(t *testing.T, b *bench) {
		b.world.GitHub.Queue("test", "fleet", time.Hour)
		b.add("a")
		b.send()
		b.expect(status{"a": cloud.Busy})
		b.machine.Preempt()
		if b.aws { // two minutes are worth waiting for
			if r := b.expect(status{"a": cloud.Busy}); !r.Preempted {
				t.Error("the report does not say soon that the VM is taken back")
			}
			time.Sleep(75 * time.Second)
		}
		if r := b.expect(status{"a": cloud.Done}); !r.Preempted {
			t.Error("the report does not say that the VM is taken back")
		}
		if b.job().Status != "completed" {
			t.Error("GitHub does not know yet that the job is lost")
		}
	}, "google", "aws")
}

// TestJobEndsAfterTheNotice: at AWS a short job still succeeds, and a runner without a job goes at once.
func TestJobEndsAfterTheNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, "aws")
		b.world.GitHub.Queue("test", "fleet", time.Minute)
		b.add("a")
		b.send()
		b.expect(status{"a": cloud.Busy})
		b.add("b")
		b.send()
		b.expect(status{"a": cloud.Busy, "b": cloud.Waiting})
		b.machine.Preempt()
		b.expect(status{"a": cloud.Busy, "b": cloud.Done})
		time.Sleep(50 * time.Second)
		b.expect(status{"a": cloud.Done, "b": cloud.Done})
		if job := b.job(); job.Result != "succeeded" {
			t.Errorf("the job %s", job.Result)
		}
	})
}

func TestBroken(t *testing.T) {
	each(t, func(t *testing.T, b *bench) {
		b.containers.Bad = func() bool { return true }
		for i, name := range []string{"a", "b", "c"} {
			b.add(name)
			b.send()
			time.Sleep(10 * time.Second)
			r, err := b.cloud.Report(t.Context(), b.vm)
			if err != nil || (r.Broken != "") != (i == 2) {
				t.Errorf("after %d bad runners: %+v, %v", i+1, r, err)
			}
		}
	})
}

func TestLonelyVMShutsDown(t *testing.T) {
	each(t, func(t *testing.T, b *bench) {
		stopped := func() bool {
			vms, err := b.cloud.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return len(vms) == 0 || vms[0].Stopped
		}
		b.world.GitHub.Queue("test", "fleet", time.Hour)
		b.add("a")
		b.send()
		time.Sleep(59 * time.Minute)
		if stopped() {
			t.Fatal("shut down with a job")
		}
		time.Sleep(20 * time.Minute)
		b.send() // a sign of the controller
		time.Sleep(29 * time.Minute)
		if stopped() {
			t.Fatal("shut down too early")
		}
		time.Sleep(3 * time.Minute)
		if !stopped() {
			t.Fatal("still running without a job and without a controller")
		}
	})
}
