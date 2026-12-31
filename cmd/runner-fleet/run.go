package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"golang.org/x/oauth2"
	googleauth "golang.org/x/oauth2/google"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/aws"
	"github.com/michalwy/runner-fleet/internal/cloud/bucket"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
	"github.com/michalwy/runner-fleet/internal/cloud/verda"
	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/dryrun"
	"github.com/michalwy/runner-fleet/internal/elsewhere"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/prometheus"
	"github.com/michalwy/runner-fleet/internal/route"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func runController(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	path := flags.String("config", "runner-fleet.yaml", "configuration `file`")
	dry := flags.Bool("dry-run", false, "follow the real jobs with imagined VMs and runners; create and change nothing")
	labels := map[string]string{}
	flags.Func("label", "with -dry-run: `profile=label`, to count the jobs that have this label in runs-on now", func(s string) error {
		profile, label, ok := strings.Cut(s, "=")
		if !ok || profile == "" || label == "" {
			return errors.New("need profile=label")
		}
		labels[profile] = label
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	c, err := config.Load(*path)
	if err != nil {
		return err
	}
	for profile := range labels {
		if _, known := c.Profiles[profile]; !known || !*dry {
			return fmt.Errorf("-label %s: need -dry-run and a profile of the configuration", profile)
		}
	}
	key, err := os.ReadFile(c.GitHub.PrivateKeyFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(out, nil))
	to := outside{
		github: github.Public, google: "https://compute.googleapis.com/compute/v1", verda: verda.API,
		// Google answers a question for the end of an operation after two minutes at the latest.
		client: &http.Client{Timeout: 3 * time.Minute},
	}
	if *dry {
		to.imagined, to.labels = dryrun.New(), labels
		log = log.With("dry_run", true)
	} else {
		if err := to.signIn(ctx, c.Provider); err != nil {
			return err
		}
	}
	return serve(ctx, c, key, to, log)
}

// googleTokens takes what GOOGLE_APPLICATION_CREDENTIALS names, a key or another identity to exchange, or the service account of a VM at
// Google.
func googleTokens(ctx context.Context) (oauth2.TokenSource, error) {
	credentials, err := googleauth.FindDefaultCredentials(ctx, google.Scope)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	return credentials.TokenSource, nil
}

// awsKeys takes whatever AWS's own programs find: a web identity, the role of a pod or of a VM at AWS. A web identity is exchanged in one
// region, which the environment need not name.
func awsKeys(ctx context.Context, region string) (sdk.Config, error) {
	c, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithHTTPClient(awshttp.NewBuildableClient().WithTimeout(time.Minute)), awsconfig.WithDefaultRegion(region))
	if err != nil {
		return c, fmt.Errorf("aws: %w", err)
	}
	return c, nil
}

// outside is what the controller talks to.
type outside struct {
	client *http.Client
	github github.Address
	google string
	tokens oauth2.TokenSource // for Google
	aws    sdk.Config
	awsAt  aws.Endpoint // nil except in tests
	verda  string

	imagined *dryrun.World     // for a dry run, in place of the clouds; GitHub is only asked then
	labels   map[string]string // for a dry run
}

// signIn finds the credentials for the clouds. With a single cloud nothing works without them, so that is an error. With several, one whose
// credentials are not there yet must not keep the others waiting, so they are looked for again whenever they are needed.
func (o *outside) signIn(ctx context.Context, p config.Provider) (err error) {
	several := len(p.Names()) > 1
	if p.Google != nil {
		if o.tokens, err = googleTokens(ctx); err != nil {
			if !several {
				return err
			}
			o.tokens = oauth2.ReuseTokenSource(nil, laterTokens{ctx})
		}
	}
	if p.AWS != nil {
		region := p.AWS.BucketRegion
		if o.aws, err = awsKeys(ctx, region); err != nil {
			if !several {
				return err
			}
			o.aws = sdk.Config{
				Region: region, HTTPClient: awshttp.NewBuildableClient().WithTimeout(time.Minute),
				Credentials: sdk.NewCredentialsCache(sdk.CredentialsProviderFunc(func(ctx context.Context) (sdk.Credentials, error) {
					found, err := awsKeys(ctx, region)
					if err != nil {
						return sdk.Credentials{}, err
					}
					return found.Credentials.Retrieve(ctx)
				})),
			}
		}
	}
	if v := p.Verda; v != nil && !several {
		_, _, err := verda.Files(v.ClientIDFile, v.ClientSecretFile)()
		_, _, other := verda.Files(v.AccessKeyFile, v.SecretKeyFile)()
		if err := errors.Join(err, other); err != nil {
			return fmt.Errorf("verda: %w", err)
		}
	}
	return nil
}

// laterTokens looks for the credentials of Google each time that a token is needed.
type laterTokens struct{ ctx context.Context }

func (l laterTokens) Token() (*oauth2.Token, error) {
	found, err := googleTokens(l.ctx)
	if err != nil {
		return nil, err
	}
	return found.Token()
}

func (o outside) source(r *github.Repository) controller.Source {
	if o.imagined != nil {
		return o.imagined.Source(r, o.labels)
	}
	return controller.GitHub(r)
}

// clouds returns those of the configuration by name. The zones are those of all candidates, by cloud.
func (o outside) clouds(c *config.Config, zones map[string][]string, log *slog.Logger) map[string]cloud.Provider {
	all := map[string]cloud.Provider{}
	if o.imagined != nil {
		for _, name := range c.Provider.Names() {
			all[name] = o.imagined.Cloud(name)
		}
		return all
	}
	if g := c.Provider.Google; g != nil {
		all[config.CloudGoogle] = google.New(google.Settings{
			Fleet: c.Fleet, Project: g.Project, Subnet: g.Subnet, Image: g.Image, DiskGB: g.DiskGB, Zones: zones[config.CloudGoogle],
		}, o.google, o.client, o.tokens)
	}
	if a := c.Provider.AWS; a != nil {
		all[config.CloudAWS] = aws.New(aws.Settings{
			Fleet: c.Fleet, Bucket: a.Bucket, BucketRegion: a.BucketRegion, Subnet: a.Subnet, SecurityGroup: a.SecurityGroup, Image: a.Image,
			InstanceProfile: a.InstanceProfile, ScheduleRole: a.ScheduleRole, DiskGB: a.DiskGB, Zones: zones[config.CloudAWS],
		}, o.aws, o.awsAt)
	}
	if c.Provider.Verda != nil {
		all[config.CloudVerda] = o.verdaOf(c, log)
	}
	return all
}

// verdaOf returns the cloud Verda. It has fixed keys only, which are read from their files each time, so that they can be replaced.
func (o outside) verdaOf(c *config.Config, log *slog.Logger) *verda.Verda {
	v := c.Provider.Verda
	client := *o.client
	client.Timeout = time.Minute
	keys := sdk.CredentialsProviderFunc(func(context.Context) (sdk.Credentials, error) {
		id, secret, err := verda.Files(v.AccessKeyFile, v.SecretKeyFile)()
		return sdk.Credentials{AccessKeyID: id, SecretAccessKey: secret}, err
	})
	return verda.New(verda.Settings{
		Fleet: c.Fleet, Image: v.Image, Bundle: v.Bundle, DiskGB: v.DiskGB, MinBalance: *v.MinBalance, GuardWithin: time.Duration(*v.GuardWithin),
		SpotMinCommitment: v.SpotMinCommitment, MaxRunTime: c.MaxAge() + controller.JobTime,
	}, o.verda, &client, verda.Files(v.ClientIDFile, v.ClientSecretFile), &bucket.Bucket{
		S3:   bucket.Client(sdk.Config{HTTPClient: &client, Credentials: keys}, v.BucketRegion, &v.BucketEndpoint),
		Name: v.Bucket, Fleet: c.Fleet,
	}, log)
}

// serve runs the fleet of a checked configuration.
func serve(ctx context.Context, c *config.Config, key []byte, to outside, log *slog.Logger) error {
	lines := status.NewLog(log.Handler())
	log = slog.New(lines)
	app := github.App{ID: c.GitHub.AppID, Key: key}
	if err := app.Check(); err != nil {
		return err
	}
	settings := controller.Settings{
		Fleet: c.Fleet, GitHubURL: to.github.Web, Policy: c.Policy(), Profiles: map[string]controller.Profile{}, MaxRetries: map[string]int{},
	}
	zones := map[string][]string{}
	for name, p := range c.Profiles {
		settings.Profiles[name], settings.MaxRetries[name] = controller.Profile{}, *p.MaxRetries
		for variant, v := range p.All() {
			own := controller.Variant{Limits: cloud.JobLimits{Memory: int64(v.JobMemory), DockerMemory: int64(v.DockerMemory)}}
			for tier, m := range v.Candidates() {
				share := v.Share(m)
				own.Candidates = append(own.Candidates, controller.Candidate{
					Tier: tier, Machine: cloud.Machine{Cloud: m.Cloud(), Type: m.Type, Zone: m.Zone, Spot: m.Spot, DiskType: m.DiskType},
					Slots: share.Slots, Limits: &cloud.JobLimits{Memory: int64(share.JobMemory), DockerMemory: int64(share.DockerMemory)},
					JobTime: m.JobTime, Price: m.Price, Extra: c.Provider.ExtraPrice(m),
				})
				zones[m.Cloud()] = append(zones[m.Cloud()], m.Zone)
			}
			settings.Profiles[name][variant] = own
		}
	}
	for _, r := range c.Repositories {
		settings.Repositories = append(settings.Repositories, controller.Repository{
			Name: r.Name, Profiles: r.Profiles, Priority: r.Priority,
			Open: func(ctx context.Context) (controller.Source, error) {
				repo, err := github.Open(ctx, to.github, app, r.Name, to.client, log)
				if err != nil {
					return nil, err
				}
				return to.source(repo), nil
			},
		})
	}
	log.Info("starting", "fleet", c.Fleet, "repositories", len(c.Repositories), "profiles", len(c.Profiles))
	var fleet *controller.Controller
	keeper, err := keep(c, func() { fleet.Tell() }, log)
	if err != nil {
		return err
	}
	if keeper != nil {
		settings.Choices, settings.Changes = chosen(keeper), changes(keeper)
	}
	fleet = controller.New(settings, to.clouds(c, zones, log), log)
	if keeper != nil {
		defer beside(ctx, keeper.Run)()
	}
	var past web.Past
	var speed func() *history.Speed
	var others *elsewhere.Watcher
	if c.Elsewhere != nil {
		others = watch(c, app, to, func() bool { return fleet.Status().Active }, log)
	}
	state := func() status.Fleet {
		f := fleet.Status()
		if others != nil {
			f.Elsewhere = others.Status()
		}
		return f
	}
	var router *route.Router
	if c.Route != nil && to.imagined == nil { // a dry run changes nothing at GitHub
		router = routes(c, app, to, state, log)
	}
	if h := c.History; h != nil && to.imagined == nil { // what is imagined is no history
		store, err := history.OpenPostgres(ctx, c.Fleet, h.Postgres.URLFile)
		if err != nil {
			return err
		}
		defer store.Close()
		recorder := history.Recorder{Store: store, Fleet: state, Keep: time.Duration(h.KeepDays) * 24 * time.Hour, Log: log}
		if c.Elsewhere != nil {
			places := c.Elsewhere.Places
			if c.Route != nil {
				places = elsewhere.WithRoute(places, c.Route.Label)
			}
			recorder.Unknown, recorder.Find = elsewhere.Other, func(machine, runner string) (string, *float64) {
				place := elsewhere.Find(places, machine, runner)
				if usd, ok := elsewhere.Price(places, place, machine); ok {
					return place, &usd
				}
				return place, nil
			}
		}
		if router != nil {
			router.Minutes, router.Recall, recorder.Answers = store.Minutes, store.Answers, router.Answers
		}
		defer beside(ctx, recorder.Run)()
		defer beside(ctx, func(ctx context.Context) { history.Recall(ctx, store, fleet.Remember, log) })()
		past = store
		if others != nil {
			others.Minutes = store.Minutes
			others.Recall = func(ctx context.Context) (p elsewhere.Past, err error) {
				p.Jobs, p.Read, err = store.Elsewhere(ctx, time.Now().Add(-status.Remembered))
				return p, err
			}
		}
		meter := history.Meter{Store: store, Leads: func() bool { return fleet.Status().Active }, Log: log}
		defer beside(ctx, meter.Run)()
		speed = meter.Speed
	}
	if others != nil {
		defer beside(ctx, others.Run)()
	}
	if router != nil {
		defer beside(ctx, router.Run)()
	}
	if c.Status != nil {
		server := web.New(func() status.Fleet {
			f := state()
			if router != nil {
				f.Route = router.Status(f)
			}
			f.DryRun = to.imagined != nil
			return f
		}, lines, version())
		server.Past, server.Speed = past, speed
		if c.Elsewhere != nil {
			server.Icons = web.Icons(c.Elsewhere.Places, log)
		}
		if c.Status.PasswordFile != "" && (to.imagined == nil || c.Status.LoginToRead) {
			password, err := readPassword(c.Status.PasswordFile)
			if err != nil {
				return err
			}
			if err := server.Protect(c.Fleet, password, c.Status.LoginToRead); err != nil {
				return err
			}
			if keeper != nil && to.imagined == nil {
				server.Switch, server.Set = keeper.Switch, keeper.Set
			}
		}
		if p := c.Status.Prometheus; p != nil && to.imagined == nil {
			server.Prometheus = true
			from := prometheus.Server{URL: p.URL, Selector: p.Selector, Client: to.client}
			defer beside(ctx, func(ctx context.Context) {
				from.Follow(ctx, fleet.Remember, func(err error) {
					if err != nil {
						log.Error("the history of the charts cannot be read; everything else goes on", "error", err)
					} else {
						log.Info("the history of the charts can be read again")
					}
				})
			})()
		}
		stop, err := listen(ctx, c.Status.Listen, server, log)
		if err != nil {
			return err
		}
		defer stop()
	}
	err = fleet.Run(ctx)
	if errors.Is(err, github.ErrTaken) {
		return fmt.Errorf("start again: %w", err)
	}
	if err == nil {
		log.Info("stopped; the VMs and their jobs go on")
	}
	return err
}

// watch prepares to look at the jobs outside the fleet.
func watch(c *config.Config, app github.App, to outside, leads func() bool, log *slog.Logger) *elsewhere.Watcher {
	w := &elsewhere.Watcher{Fleet: c.Fleet, Web: to.github.Web, Config: *c.Elsewhere, Leads: leads, Log: log}
	if c.Route != nil {
		w.Asks = c.Route.Label
	}
	accounts := map[string]*github.Account{}
	account := func(name string) (*github.Account, error) { // of a repository
		owner := strings.ToLower(path.Dir(name))
		if accounts[owner] != nil {
			return accounts[owner], nil
		}
		as := app
		if own := c.Elsewhere.GitHub; own != nil {
			key, err := os.ReadFile(own.PrivateKeyFile) // only now, because the fleet does not need it
			if err != nil {
				return nil, err
			}
			as = github.App{ID: own.AppID, Key: key}
		}
		a, err := github.OpenAccount(to.github, as, owner, to.client)
		if err != nil {
			return nil, err
		}
		accounts[owner] = a
		return a, nil
	}
	w.Own = c.Elsewhere.GitHub != nil
	for _, name := range c.Elsewhere.Repositories {
		owner := strings.ToLower(path.Dir(name))
		if !slices.ContainsFunc(w.Accounts, func(a elsewhere.Account) bool { return a.Owner == owner }) {
			w.Accounts = append(w.Accounts, elsewhere.Account{Owner: owner, Open: func() (*github.Account, error) { return account(name) }})
		}
	}
	for _, r := range c.Repositories {
		ours := r.Profiles
		if r.Route {
			ours = append(slices.Clone(ours), c.Route.Label) // those that ask run nowhere
		}
		owner := strings.ToLower(path.Dir(r.Name))
		if !slices.ContainsFunc(w.Fleets, func(a elsewhere.Account) bool { return a.Owner == owner }) {
			w.Fleets = append(w.Fleets, elsewhere.Account{Owner: owner, Open: sync.OnceValues(func() (*github.Account, error) {
				return github.OpenAccount(to.github, app, owner, to.client)
			})})
		}
		w.Repositories = append(w.Repositories, elsewhere.Repository{
			Name: r.Name, Profiles: ours,
			Open: func(ctx context.Context) (*github.Reader, error) {
				if w.Own {
					a, err := account(r.Name)
					if err != nil {
						return nil, err
					}
					return a.Reader(r.Name), nil
				}
				repo, err := github.Open(ctx, to.github, app, r.Name, to.client, log)
				if err != nil {
					return nil, err
				}
				return repo.Reader(), nil
			},
		})
	}
	return w
}

// routes prepares to tell workflows where their jobs should run.
func routes(c *config.Config, app github.App, to outside, state func() status.Fleet, log *slog.Logger) *route.Router {
	r := route.New(c)
	r.Web, r.State, r.Log = to.github.Web, state, log
	for _, one := range c.Repositories {
		if one.Route {
			r.Repositories = append(r.Repositories, route.Repository{Name: one.Name, Open: func(ctx context.Context) (route.Source, error) {
				repo, err := github.Open(ctx, to.github, app, one.Name, to.client, log)
				if err != nil {
					return nil, err
				}
				return repo, nil
			}})
		}
	}
	return r
}

// listen shows the state of the fleet until the returned function is called. The fleet goes on without it if it fails later.
func listen(ctx context.Context, address string, server *web.Server, log *slog.Logger) (stop func(), err error) {
	var c net.ListenConfig
	l, err := c.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("status.listen: %w", err)
	}
	log.Info("status page", "address", l.Addr().String())
	return beside(ctx, func(ctx context.Context) {
		if err := server.Serve(ctx, l, log); err != nil {
			log.Error("the status page has stopped", "error", err)
		}
	}), nil
}

// beside runs a function until the returned one is called.
func beside(ctx context.Context, f func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); f(ctx) }()
	return func() { cancel(); <-done }
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "unknown"
}
