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

// serve runs the fleet of a checked configuration, which has one profile and one repository in this version.
func serve(ctx context.Context, c *config.Config, key []byte, at places, client *http.Client, tokens oauth2.TokenSource, log *slog.Logger) error {
	lines := status.NewLog(log.Handler())
	log = slog.New(lines)
	repository := c.Repositories[0]
	name := repository.Profiles[0]
	profile := c.Profiles[name]
	settings := controller.Settings{
		Fleet: c.Fleet, GitHubURL: at.github.Web, Repository: repository.Name, Profile: name, Policy: c.Policy(name),
		Limits: cloud.JobLimits{Memory: int64(profile.JobMemory), DockerMemory: int64(profile.DockerMemory)},
	}
	var zones []string
	for _, v := range profile.VMs {
		settings.Machines = append(settings.Machines, cloud.Machine{Type: v.Type, Zone: v.Zone, Spot: v.Spot, DiskType: v.DiskType})
		zones = append(zones, v.Zone)
	}
	g := c.Provider.Google
	provider := google.New(google.Settings{
		Fleet: c.Fleet, Project: g.Project, Subnet: g.Subnet, Image: g.Image, DiskGB: g.DiskGB, Zones: zones,
	}, at.google, client, tokens)

	log.Info("starting", "fleet", c.Fleet, "repository", repository.Name, "profile", name)
	repo, err := github.Open(ctx, at.github, github.App{ID: c.GitHub.AppID, Key: key}, repository.Name, client, log)
	if err != nil {
		return err
	}
	// Before anything is created there, so that a public repository gets no scale set.
	private, err := repo.IsPrivate(ctx)
	if err != nil {
		return err
	}
	if !private {
		return controller.ErrPublic
	}
	set, err := repo.ScaleSet(ctx, name)
	if err != nil {
		return err
	}
	fleet := controller.New(settings, provider, repo, set, log)
	if c.Status != nil {
		stop, err := listen(ctx, c.Status.Listen, web.New(fleet.Status, lines, version()), log)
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
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(ctx, l, log); err != nil {
			log.Error("the status page has stopped", "error", err)
		}
	}()
	return func() { cancel(); <-done }, nil
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "unknown"
}
