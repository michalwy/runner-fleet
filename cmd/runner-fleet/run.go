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
	"runtime/debug"
	"syscall"
	"time"

	"golang.org/x/oauth2"
	googleauth "golang.org/x/oauth2/google"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func runController(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	path := flags.String("config", "runner-fleet.yaml", "configuration `file`")
	if err := flags.Parse(args); err != nil {
		return err
	}
	c, err := config.Load(*path)
	if err != nil {
		return err
	}
	key, err := os.ReadFile(c.GitHub.PrivateKeyFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	tokens, err := googleTokens(ctx)
	if err != nil {
		return err
	}
	// Google answers a question for the end of an operation after two minutes at the latest.
	client := &http.Client{Timeout: 3 * time.Minute}
	at := places{github: github.Public, google: "https://compute.googleapis.com/compute/v1"}
	return serve(ctx, c, key, at, client, tokens, slog.New(slog.NewJSONHandler(out, nil)))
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

type places struct {
	github github.Address
	google string
}

// serve runs the fleet of a checked configuration.
func serve(ctx context.Context, c *config.Config, key []byte, at places, client *http.Client, tokens oauth2.TokenSource, log *slog.Logger) error {
	lines := status.NewLog(log.Handler())
	log = slog.New(lines)
	app := github.App{ID: c.GitHub.AppID, Key: key}
	if err := app.Check(); err != nil {
		return err
	}
	settings := controller.Settings{Fleet: c.Fleet, GitHubURL: at.github.Web, Policy: c.Policy(), Profiles: map[string]controller.Profile{}}
	var zones []string
	for name, p := range c.Profiles {
		settings.Profiles[name] = controller.Profile{}
		for variant, v := range p.All() {
			own := controller.Variant{Limits: cloud.JobLimits{Memory: int64(v.JobMemory), DockerMemory: int64(v.DockerMemory)}}
			for _, m := range v.VMs {
				own.Machines = append(own.Machines, cloud.Machine{Type: m.Type, Zone: m.Zone, Spot: m.Spot, DiskType: m.DiskType})
				zones = append(zones, m.Zone)
			}
			settings.Profiles[name][variant] = own
		}
	}
	for _, r := range c.Repositories {
		settings.Repositories = append(settings.Repositories, controller.Repository{
			Name: r.Name, Profiles: r.Profiles, Priority: r.Priority,
			Open: func(ctx context.Context) (controller.Source, error) {
				repo, err := github.Open(ctx, at.github, app, r.Name, client, log)
				if err != nil {
					return nil, err
				}
				return controller.GitHub(repo), nil
			},
		})
	}
	g := c.Provider.Google
	provider := google.New(google.Settings{
		Fleet: c.Fleet, Project: g.Project, Subnet: g.Subnet, Image: g.Image, DiskGB: g.DiskGB, Zones: zones,
	}, at.google, client, tokens)

	log.Info("starting", "fleet", c.Fleet, "repositories", len(c.Repositories), "profiles", len(c.Profiles))
	var fleet *controller.Controller
	keeper, err := keep(c, func() { fleet.Tell() }, log)
	if err != nil {
		return err
	}
	if keeper != nil {
		settings.Choices = chosen(keeper)
	}
	fleet = controller.New(settings, provider, log)
	if keeper != nil {
		defer beside(ctx, keeper.Run)()
	}
	if c.Status != nil {
		server := web.New(fleet.Status, lines, version())
		if c.Status.PasswordFile != "" {
			if server.Password, err = readPassword(c.Status.PasswordFile); err != nil {
				return err
			}
			server.Switch = keeper.Switch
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
