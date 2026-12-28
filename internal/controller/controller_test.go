package controller_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"golang.org/x/oauth2"

	"github.com/michalwy/runner-fleet/internal/agent"
	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/aws"
	"github.com/michalwy/runner-fleet/internal/cloud/bucket"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
	"github.com/michalwy/runner-fleet/internal/cloud/verda"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

// fleet is the whole system: the real controller and the real agents, GitHub and Google pretended.
type fleet struct {
	t        *testing.T
	world    *pretend.World
	settings controller.Settings
	log      *slog.Logger

	mu       sync.Mutex
	aws      bool
	verda    *verda.Settings // nil: not used
	noKey    map[string]bool // clouds for which the controller has no valid key now
	last     *controller.Controller
	ends     []error     // of all controllers
	noBoot   func() bool // the agent of a new VM never starts
	badStart func() bool // a container ends at once
	uses     cloud.Usage // by each job
}

func newFleet(t *testing.T, trouble func(*http.Request) pretend.Trouble) *fleet {
	f := &fleet{
		t: t, world: pretend.NewWorld(t, trouble), log: slog.New(slog.DiscardHandler),
		settings: controller.Settings{
			Fleet: "example", GitHubURL: "https://github.com",
			Policy: policy.Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]policy.Profile{
				"fleet":   {Slots: 2, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour},
				"release": {Slots: 1, IdleTimeout: 2 * time.Minute, MaxAge: 12 * time.Hour},
			}},
			MaxRetries: map[string]int{"fleet": 3, "release": 3},
			Profiles: map[string]controller.Profile{
				"fleet": {"": {Limits: cloud.JobLimits{Memory: 6 << 30}, Candidates: []controller.Candidate{
					{Tier: 1, Machine: cloud.Machine{Cloud: "google", Type: "n4d-standard-4", Zone: "europe-west1-b", Spot: true, DiskType: "hyperdisk-balanced"}},
					{Tier: 2, Machine: cloud.Machine{Cloud: "google", Type: "e2-standard-4", Zone: "europe-west1-c", DiskType: "pd-balanced"}},
				}}},
				"release": {"": {Limits: cloud.JobLimits{Memory: 12 << 30}, Candidates: []controller.Candidate{
					{Tier: 1, Machine: cloud.Machine{Cloud: "google", Type: "n4d-standard-8", Zone: "europe-west1-b", DiskType: "hyperdisk-balanced"}},
				}}},
			},
		},
	}
	f.serve("example/app", 0, "fleet")
	if os.Getenv("RUNNER_FLEET_TEST_LOG") != "" {
		f.log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	boot := func(vm context.Context, mailbox agent.Mailbox, shutdown func()) {
		f.mu.Lock()
		dead := f.noBoot != nil && f.noBoot()
		f.mu.Unlock()
		if dead {
			return
		}
		if m, ok := mailbox.(*agent.AWS); ok && agent.Retry(vm, f.log, "mailbox", func() error { return m.Open(vm) }) != nil {
			return
		}
		containers := pretend.NewContainers(vm, f.world.GitHub)
		containers.Bad, containers.Used = f.badStart, f.uses
		agent.New(mailbox, containers, shutdown, f.log).Run(vm)
	}
	f.world.Google.Boot = func(vm context.Context, m *pretend.Machine) {
		boot(vm, agent.NewGoogle(m.MetadataURL(f.world.URL), f.world.Client), m.Shutdown)
	}
	f.world.AWS.Boot = func(vm context.Context, m *pretend.Instance) {
		boot(vm, agent.NewAWS(m.Client(f.world), f.world.Endpoint), m.Shutdown)
	}
	f.world.Verda.Boot = func(vm context.Context, m *pretend.Server) {
		mailbox, err := agent.NewLinks([]byte(m.Links), f.world.Client)
		if err != nil {
			t.Error(err)
			return
		}
		boot(vm, mailbox, m.Shutdown)
	}
	t.Cleanup(func() {
		for _, m := range f.machines() {
			m.Vanish()
		}
		time.Sleep(time.Hour) // GitHub notices everything
	})
	return f
}

// serve adds a repository to the configuration.
func (f *fleet) serve(name string, priority int, profiles ...string) {
	at := github.Address{Web: f.world.URL, API: f.world.URL + "/api/v3"}
	f.settings.Repositories = append(f.settings.Repositories, controller.Repository{
		Name: name, Profiles: profiles, Priority: priority,
		Open: func(ctx context.Context) (controller.Source, error) {
			repo, err := github.Open(ctx, at, github.App{ID: 1, Key: pretend.AppKey()}, name, f.world.Client, f.log)
			if err != nil {
				return nil, err
			}
			return controller.GitHub(repo), nil
		},
	})
}

// profile changes a profile.
func (f *fleet) profile(name string, change func(*policy.Profile)) {
	p := f.settings.Policy.Profiles[name]
	change(&p)
	f.settings.Policy.Profiles[name] = p
}

// start runs a controller until the returned function stops it. The function returns what Run returned.
func (f *fleet) start() (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- f.run(ctx) }()
	stop = sync.OnceValue(func() error { cancel(); return <-ended })
	f.t.Cleanup(func() { _ = stop() })
	return stop
}

func (f *fleet) provider() *google.Google {
	return google.New(google.Settings{
		Fleet: "example", Project: "my-ci-project", Subnet: "ci", DiskGB: 50, Zones: []string{"europe-west1-b", "europe-west1-c", "europe-west1-d"},
	}, f.world.URL+"/compute/v1", f.world.Client, tokens{f})
}

// tokens are those for Google.
type tokens struct{ f *fleet }

func (t tokens) Token() (*oauth2.Token, error) {
	if err := t.f.keyOf("google"); err != nil {
		return nil, err
	}
	return t.f.world.Tokens().Token()
}

func (f *fleet) keyOf(in string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noKey[in] {
		return errors.New("open /var/run/secrets/token: no such file or directory")
	}
	return nil
}

// takeKey takes the key of a cloud away from the controller, or gives it back.
func (f *fleet) takeKey(in string, gone bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noKey == nil {
		f.noKey = map[string]bool{}
	}
	f.noKey[in] = gone
}

// useAWS puts a tier at AWS between the two candidates at Google, and AWS alone below the other profile.
func (f *fleet) useAWS() {
	f.aws = true
	at := func(tier int, zone string, spot bool) controller.Candidate {
		return controller.Candidate{Tier: tier, Machine: cloud.Machine{Cloud: "aws", Type: "m7a.xlarge", Zone: zone, Spot: spot, DiskType: "gp3"}}
	}
	own, release := f.settings.Profiles["fleet"][""], f.settings.Profiles["release"][""]
	last := own.Candidates[1]
	last.Tier = 3
	own.Candidates = []controller.Candidate{own.Candidates[0], at(2, "eu-central-1a", true), at(2, "eu-west-1b", true), last}
	release.Candidates = []controller.Candidate{at(1, "eu-central-1b", false)}
	f.settings.Profiles["fleet"], f.settings.Profiles["release"] = controller.Profile{"": own}, controller.Profile{"": release}
}

// useVerda puts Verda in the first place for both profiles, before what is there.
func (f *fleet) useVerda() {
	f.verda = &verda.Settings{Fleet: "example", Image: "24.04.base", Bundle: "runner-fleet/bundle", DiskGB: 50, MinBalance: 10, MaxRunTime: 18 * time.Hour}
	for name, kind := range map[string]string{"fleet": "CPU-TURIN.4V.16G", "release": "CPU-TURIN.8V.32G"} {
		own := f.settings.Profiles[name][""]
		all := []controller.Candidate{{Tier: 1, Machine: cloud.Machine{Cloud: "verda", Type: kind, Zone: "FIN-03", Spot: name == "fleet", DiskType: "NVMe"}}}
		for _, c := range own.Candidates {
			c.Tier++
			all = append(all, c)
		}
		own.Candidates = all
		f.settings.Profiles[name] = controller.Profile{"": own}
	}
}

func (f *fleet) ofVerda() *verda.Verda {
	return verda.New(*f.verda, f.world.URL+"/verda/v1", f.world.Client, func() (string, string, error) {
		if err := f.keyOf("verda"); err != nil {
			return "", "", err
		}
		return f.world.VerdaSecret()
	}, &bucket.Bucket{S3: f.world.VerdaBucket(func() error { return f.keyOf("verda") }), Name: "my-ci-mailbox", Fleet: "example"}, f.log)
}

func (f *fleet) clouds() map[string]cloud.Provider {
	all := map[string]cloud.Provider{"google": f.provider()}
	if f.aws {
		keys := f.world.Keys()
		valid := keys.Credentials
		keys.Credentials = sdk.CredentialsProviderFunc(func(ctx context.Context) (sdk.Credentials, error) {
			if err := f.keyOf("aws"); err != nil {
				return sdk.Credentials{}, err
			}
			return valid.Retrieve(ctx)
		})
		all["aws"] = aws.New(aws.Settings{
			Fleet: "example", Bucket: "my-ci-mailbox", BucketRegion: "eu-central-1", Subnet: "ci", SecurityGroup: "ci", Image: "runner-fleet",
			InstanceProfile: "runner-fleet-vm", DiskGB: 50, Zones: []string{"eu-central-1a", "eu-central-1b", "eu-west-1b"},
		}, keys, f.world.Endpoint)
	}
	if f.verda != nil {
		all["verda"] = f.ofVerda()
	}
	return all
}

// machine is a VM of any cloud.
type machine struct {
	Cloud, Name     string
	Created, Gone   time.Time
	Vanish, Preempt func()
}

// machines returns every VM that was ever created, those of Google first.
func (f *fleet) machines() (all []machine) {
	ofGoogle, ofAWS := f.world.Google.All(), f.world.AWS.All()
	f.world.Google.Lock()
	for _, m := range ofGoogle {
		all = append(all, machine{"google", m.Name, m.Created, m.Gone, m.Vanish, m.Preempt})
	}
	f.world.Google.Unlock()
	f.world.AWS.Lock()
	for _, m := range ofAWS {
		all = append(all, machine{"aws", m.Name, m.Created, m.Gone, m.Vanish, m.Preempt})
	}
	f.world.AWS.Unlock()
	ofVerda := f.world.Verda.All()
	f.world.Verda.Lock()
	defer f.world.Verda.Unlock()
	for _, m := range ofVerda {
		all = append(all, machine{"verda", m.Name, m.Created, m.Gone, m.Vanish, m.Vanish}) // it gives no notice
	}
	return all
}

func (f *fleet) run(ctx context.Context) error {
	var err error
	for ctx.Err() == nil { // the program ends with an error, and whoever runs it starts it again
		c := controller.New(f.settings, f.clouds(), f.log)
		f.mu.Lock()
		f.last = c
		f.mu.Unlock()
		err = c.Run(ctx)
		f.mu.Lock()
		f.ends = append(f.ends, err)
		f.mu.Unlock()
		if err == nil || errors.Is(err, controller.ErrPublic) {
			return err
		}
		time.Sleep(5 * time.Second)
	}
	return err
}

func (f *fleet) status() status.Fleet {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last.Status()
}

func (f *fleet) remember(shares []status.Share, prices ...status.VMPrice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last.Remember(status.Past{Shares: shares, Prices: prices})
}

func (f *fleet) queue(n int, d time.Duration) {
	for i := range n {
		f.world.GitHub.Queue(fmt.Sprintf("job-%d", i), "fleet", d)
	}
}

// check waits until all is quiet, and looks for anything that is left or went wrong.
func (f *fleet) check(jobs int, wait time.Duration) []pretend.Job {
	f.t.Helper()
	time.Sleep(wait)
	all := f.world.GitHub.Jobs()
	if len(all) != jobs {
		f.t.Errorf("%d jobs, want %d", len(all), jobs)
	}
	for _, j := range all {
		if j.Status != "completed" {
			f.t.Errorf("%s is still %s", j.Name, j.Status)
		}
	}
	if vms := slices.Concat(f.world.Google.VMs(), f.world.AWS.VMs(), f.world.Verda.VMs(), f.world.Verda.Disks()); len(vms) > 0 {
		f.t.Errorf("VMs left: %v", vms)
	}
	if faults := slices.Concat(f.world.Google.Faults, f.world.AWS.Faults, f.world.Verda.Faults); len(faults) > 0 {
		f.t.Errorf("%d faults, the first: %s", len(faults), faults[0])
	}
	if n := f.mostVMs(); n > f.settings.Policy.MaxVMs {
		f.t.Errorf("%d VMs at once, only %d are allowed", n, f.settings.Policy.MaxVMs)
	}
	return all
}

func (f *fleet) succeeded(jobs []pretend.Job) {
	f.t.Helper()
	for _, j := range jobs {
		if j.Result != "succeeded" {
			f.t.Errorf("%s on %s: %s", j.Name, j.Runner, j.Result)
		}
	}
}

// mostVMs counts how many VMs existed at the same time.
func (f *fleet) mostVMs() (most int) {
	all := f.machines()
	for _, a := range all {
		n := 0
		for _, b := range all {
			if !b.Created.After(a.Created) && (b.Gone.IsZero() || b.Gone.After(a.Created)) {
				n++
			}
		}
		most = max(most, n)
	}
	return most
}

func TestFromZeroAndBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		time.Sleep(10 * time.Minute)
		if n := len(f.world.Google.All()); n > 0 {
			t.Fatalf("%d VMs without a job", n)
		}
		f.queue(3, 4*time.Minute)
		time.Sleep(7 * time.Minute)
		f.queue(4, 4*time.Minute) // the VMs are still warm
		jobs := f.check(7, 30*time.Minute)
		f.succeeded(jobs)
		if n := len(f.world.Google.All()); n != 2 {
			t.Errorf("%d VMs, want 2 that are used again", n)
		}
		for i, j := range jobs {
			limit := 90 * time.Second
			if i >= 3 {
				limit = 30 * time.Second
			}
			if waited := j.Started.Sub(j.Queued); waited > limit {
				t.Errorf("%s waited %s", j.Name, waited)
			}
		}
		if n := f.world.GitHub.Runners(); n > 0 {
			t.Errorf("%d runners left at GitHub", n)
		}
		for _, m := range f.world.Google.All() {
			if life := m.Gone.Sub(m.Created); life > 25*time.Minute {
				t.Errorf("%s lived for %s", m.Name, life)
			}
		}
	})
}

// The status page and the log must not say for half a minute that a job waits when it runs.
func TestStartIsSeenSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		time.Sleep(10 * time.Minute)
		f.queue(4, 4*time.Minute)
		for range 90 {
			time.Sleep(time.Second)
			began := 0
			for _, j := range f.world.GitHub.Jobs() {
				if !j.Started.IsZero() && time.Since(j.Started) > 8*time.Second {
					began++
				}
			}
			if seen := f.status().Queues[0].Running; seen < began {
				t.Fatalf("%d jobs began more than 8 s ago, but only %d are seen", began, seen)
			}
		}
		if seen := f.status().Queues[0].Running; seen != 4 {
			t.Errorf("%d jobs are seen, want 4", seen)
		}
		f.check(4, 30*time.Minute)
	})
}

func TestLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.settings.Policy.MaxVMs = 2
		f.settings.Policy.MaxVMHours = 3
		f.start()
		f.queue(24, 30*time.Minute) // 6 hours for two VMs
		time.Sleep(4 * time.Hour)
		used := 0.0
		for _, m := range f.world.Google.All() {
			until := m.Gone
			if until.IsZero() {
				until = time.Now()
			}
			used += until.Sub(m.Created).Hours()
		}
		// What exists at the limit goes on, but nothing new comes.
		if n := len(f.world.Google.All()); n != 2 {
			t.Errorf("%d VMs, want 2", n)
		}
		t.Logf("%.1f VM hours at the limit of 3", used)
		f.succeeded(f.check(24, 72*time.Hour))
	})
}

func TestNextCandidate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.world.Google.Full = func(_, _ string, spot bool) bool { return spot }
		f.start()
		f.queue(1, time.Minute)
		f.succeeded(f.check(1, 30*time.Minute))
		if m := f.world.Google.All(); len(m) != 1 || m[0].Spot || m[0].Zone != "europe-west1-c" {
			t.Errorf("want one ordinary VM in the other zone, got %+v", m)
		}
	})
}

// alike puts one more candidate into the first tier.
func (f *fleet) alike() {
	own := f.settings.Profiles["fleet"][""]
	own.Candidates = slices.Insert(slices.Clone(own.Candidates), 1, controller.Candidate{
		Tier: 1, Machine: cloud.Machine{Cloud: "google", Type: "c4d-standard-4", Zone: "europe-west1-d", Spot: true, DiskType: "hyperdisk-balanced"},
	})
	f.settings.Profiles["fleet"][""] = own
}

// TestTier: when one candidate of a tier has no room, the other one is tried before the next tier, whichever was drawn first.
func TestTier(t *testing.T) {
	for _, full := range []string{"europe-west1-b", "europe-west1-d", "both"} {
		for range 10 {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				f.alike()
				f.world.Google.Full = func(zone, _ string, spot bool) bool { return spot && (full == "both" || zone == full) }
				f.start()
				f.queue(1, time.Minute)
				f.succeeded(f.check(1, 30*time.Minute))
				want := map[string]string{"europe-west1-b": "europe-west1-d", "europe-west1-d": "europe-west1-b", "both": "europe-west1-c"}[full]
				if m := f.world.Google.All(); len(m) != 1 || m[0].Zone != want {
					t.Errorf("without room in %s: want one VM in %s, got %+v", full, want, m)
				}
			})
		}
	}
}

// TestListBeforeNoCapacity: the cloud lists a VM without capacity as one that stops, a moment before it says why. That must not start
// another one of the same kind. The list comes every 30 seconds, so the job comes at any second in between.
func TestListBeforeNoCapacity(t *testing.T) {
	for second := range 30 {
		synctest.Test(t, func(t *testing.T) {
			f := newFleet(t, nil)
			tries := 0
			f.world.Google.Full = func(_, _ string, spot bool) bool {
				if spot {
					tries++
				}
				return spot
			}
			f.start()
			time.Sleep(time.Minute + time.Duration(second)*time.Second)
			f.queue(1, 10*time.Second)
			time.Sleep(50 * time.Second)
			f.world.Google.Lock()
			if tries != 1 {
				t.Errorf("second %d: the first kind of VM was tried %d times", second, tries)
			}
			f.world.Google.Unlock()
			f.succeeded(f.check(1, 30*time.Minute))
			s := f.status()
			if len(s.Taken) != 0 || len(s.Refused) != 1 || !s.Refused[0].Spot || s.Refused[0].Type == "" || s.Refused[0].Profile != "fleet" {
				t.Errorf("second %d: taken %v, refused %+v", second, s.Taken, s.Refused)
			}
		})
	}
}

func TestBadImage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		bad := true
		f.noBoot = func() bool { return bad }
		f.start()
		f.queue(1, time.Minute)
		time.Sleep(2 * time.Hour)
		if n := len(f.world.Google.All()); n > 20 {
			t.Errorf("%d VMs in two hours, although none works", n)
		}
		f.mu.Lock()
		bad = false
		f.mu.Unlock()
		f.succeeded(f.check(1, time.Hour))
	})
}

func TestRunnersThatEndAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		begin := time.Now()
		f.badStart = func() bool { return time.Since(begin) < 30*time.Minute }
		f.start()
		f.queue(2, time.Minute)
		f.succeeded(f.check(2, 2*time.Hour))
	})
}

func TestPublicRepository(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.world.GitHub.SetPublic("example/app", true)
		if err := f.run(t.Context()); !errors.Is(err, controller.ErrPublic) {
			t.Fatalf("at the start: %v", err)
		}
		f.world.GitHub.SetPublic("example/app", false)
		f.start()
		time.Sleep(time.Minute)
		synctest.Wait()
		f.world.GitHub.SetPublic("example/app", true)
		time.Sleep(time.Hour)
		f.queue(1, time.Minute)
		time.Sleep(time.Hour)
		if n := len(f.world.Google.All()); n > 0 {
			t.Errorf("%d VMs for a public repository", n)
		}
		synctest.Wait()
		f.world.GitHub.SetPublic("example/app", false)
		f.succeeded(f.check(1, 2*time.Hour))
	})
}

func TestSecondControllerDoesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		first := f.start()
		time.Sleep(time.Minute)
		f.start()
		f.queue(2, 10*time.Minute)
		time.Sleep(5 * time.Minute)
		if n := len(f.world.Google.All()); n != 1 {
			t.Errorf("%d VMs, want 1", n)
		}
		_ = first() // the second one takes over
		f.succeeded(f.check(2, 30*time.Minute))
		if n := len(f.world.Google.All()); n != 1 {
			t.Errorf("%d VMs, want 1", n)
		}
	})
}

// TestRestartAtEveryStep stops the controller once at each second of a short story.
func TestRestartAtEveryStep(t *testing.T) {
	for at := range 40 {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				stop := f.start()
				f.queue(3, 3*time.Minute)
				time.Sleep(time.Duration(at) * 17 * time.Second)
				_ = stop()
				time.Sleep(time.Duration(at%5) * time.Minute)
				f.start()
				f.succeeded(f.check(3, time.Hour))
			})
		})
	}
}

// TestRandom lets everything go wrong at once: calls that fail or whose answers are lost, no capacity, VMs that vanish or never
// start, containers that end at once, and a controller that is stopped again and again.
func TestRandom(t *testing.T) {
	for seed := range uint64(40) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { randomStory(t, seed, "google") })
		})
	}
}

// TestRandomTwoClouds is the same with Google and AWS.
func TestRandomTwoClouds(t *testing.T) {
	for seed := range uint64(12) { // each combination of what depends on the seed once
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { randomStory(t, seed, "aws") })
		})
	}
}

// TestRandomVerda is the same with Google and Verda.
func TestRandomVerda(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { randomStory(t, seed, "verda") })
		})
	}
}

// randomStory has a second cloud beside Google, unless that is Google again.
func randomStory(t *testing.T, seed uint64, second string) {
	two := second != "google"
	var mu sync.Mutex
	source := rand.New(rand.NewPCG(seed, 0))
	calm := false // at the end nothing goes wrong any more
	chance := func(p float64) bool {
		mu.Lock()
		defer mu.Unlock()
		return !calm && source.Float64() < p
	}
	number := func(n int) int {
		mu.Lock()
		defer mu.Unlock()
		return source.IntN(n)
	}
	f := newFleet(t, func(*http.Request) pretend.Trouble {
		if !chance(0.06) {
			return pretend.None
		}
		return []pretend.Trouble{pretend.Refused, pretend.AnswerLost}[number(2)]
	})
	switch second {
	case "aws":
		f.useAWS()
		f.world.AWS.Late = time.Duration(number(20)) * time.Second
	case "verda":
		f.useVerda()
		f.world.Verda.Late = time.Duration(number(20)) * time.Second
	}
	f.settings.Policy.MaxVMs = 1 + number(4)
	if two && seed%3 > 0 {
		f.settings.Policy.MaxVMs += 2
		f.settings.Policy.MaxVMsIn = map[string]int{"google": 1 + number(3), second: 1 + number(2)}
	}
	for name := range f.settings.Policy.Profiles {
		f.profile(name, func(p *policy.Profile) {
			p.Slots = 1 + number(3)
			p.MaxAge = time.Duration(20+number(100)) * time.Minute
		})
	}
	if seed%5 > 2 {
		f.settings.Profiles["fleet"][""].Candidates[number(2)].Slots = 1 + number(5)
	}
	if two && seed%2 > 0 {
		f.profile("fleet", func(p *policy.Profile) { p.Choose = policy.Choose{By: policy.ByCost, Similar: 0.1} })
		price := func(string, string) float64 { return 0.01 * float64(number(20)) }
		f.world.Google.Prices, f.world.AWS.Prices = price, price
		f.world.Verda.Prices = func(kind string) float64 { return price(kind, "") }
	}
	labels := map[string][]string{"example/app": {"fleet"}}
	if seed%2 > 0 {
		f.serve("example/api", number(2), "fleet", "release")
		f.serve("example/web", number(2), "release")
		labels["example/api"], labels["example/web"] = []string{"fleet", "release"}, []string{"release"}
	}
	oneJob := seed%4 == 3
	if oneJob {
		f.profile("release", func(p *policy.Profile) { p.Slots, p.NoReuse = 1, true })
	}
	if seed%4 > 1 {
		f.alike()
	}
	var active atomic.Pointer[string]
	if seed%3 > 0 {
		f.variants(func() (string, bool) {
			if name := active.Load(); name != nil {
				return *name, true
			}
			return "", false
		})
	}
	f.world.Google.Full = func(string, string, bool) bool { return chance(0.2) || two && chance(0.4) }
	f.world.AWS.Full = func(string, string, bool) bool { return chance(0.2) }
	f.world.Verda.Full = func(string, string, bool) bool { return chance(0.2) }
	f.world.Verda.Taken = func(string, string, bool) bool { return chance(0.1) }
	f.noBoot = func() bool { return chance(0.1) }
	f.badStart = func() bool { return chance(0.05) }

	var vanished []string
	stop := f.start()
	jobs := 0
	for range 120 {
		time.Sleep(time.Duration(number(120)) * time.Second)
		if seed%3 > 0 && number(6) == 0 {
			name := []string{"cheap", "fast", "gone"}[number(3)]
			active.Store(&name)
			f.tell()
		}
		switch number(8) {
		case 0, 1:
			n := 1 + number(5)
			jobs += n
			for i := range n {
				repo := f.settings.Repositories[number(len(f.settings.Repositories))].Name
				label := labels[repo][number(len(labels[repo]))]
				f.world.GitHub.QueueIn(repo, fmt.Sprintf("job-%d-%d", jobs, i), label, time.Duration(10+number(900))*time.Second)
			}
		case 2:
			_ = stop()
			time.Sleep(time.Duration(number(200)) * time.Second)
			if two && chance(0.6) {
				in := []string{"google", second}[number(2)]
				f.takeKey(in, true)
				time.AfterFunc(time.Duration(number(900))*time.Second, func() { f.takeKey(in, false) })
			}
			stop = f.start()
		case 3:
			all := slices.DeleteFunc(f.machines(), func(m machine) bool { return !m.Gone.IsZero() })
			if len(all) > 0 && chance(0.5) {
				m := all[number(len(all))]
				vanished = append(vanished, m.Name)
				if chance(0.5) {
					m.Preempt()
				} else {
					m.Vanish()
				}
			}
		}
	}
	mu.Lock()
	calm = true
	mu.Unlock()
	repeated := 0
	all := f.check(jobs, 24*time.Hour)
	if oneJob {
		f.eachItsOwn(slices.DeleteFunc(slices.Clone(all), func(j pretend.Job) bool { return j.Label != "release" }))
	}
	for _, j := range all {
		repeated += j.Attempts - 1
		if j.Result == "succeeded" {
			continue
		}
		if !slices.ContainsFunc(vanished, func(vm string) bool { return strings.HasPrefix(j.Runner, vm+"-") }) {
			t.Errorf("%s was lost on %s, a VM that the cloud did not take", j.Name, j.Runner)
		}
		if j.Attempts <= 3 {
			t.Errorf("%s was lost on %s in attempt %d, and not repeated", j.Name, j.Runner, j.Attempts)
		}
	}
	t.Logf("%d VMs taken, %d jobs repeated", len(vanished), repeated)
}
