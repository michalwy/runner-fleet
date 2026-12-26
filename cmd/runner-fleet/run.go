package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/oauth2"
	googleauth "golang.org/x/oauth2/google"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/github"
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
	credentials, err := googleauth.FindDefaultCredentials(ctx, google.Scope)
	if err != nil {
		return fmt.Errorf("google: %w", err)
	}
	// Google answers a question for the end of an operation after two minutes at the latest.
	client := &http.Client{Timeout: 3 * time.Minute}
	at := places{github: github.Public, google: "https://compute.googleapis.com/compute/v1"}
	return serve(ctx, c, key, at, client, credentials.TokenSource, slog.New(slog.NewJSONHandler(out, nil)))
}

type places struct {
	github github.Address
	google string
}

// serve runs the fleet of a checked configuration, which has one profile and one repository in this version.
func serve(ctx context.Context, c *config.Config, key []byte, at places, client *http.Client, tokens oauth2.TokenSource, log *slog.Logger) error {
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
	err = controller.New(settings, provider, repo, set, log).Run(ctx)
	if errors.Is(err, github.ErrTaken) {
		return fmt.Errorf("start again: %w", err)
	}
	if err == nil {
		log.Info("stopped; the VMs and their jobs go on")
	}
	return err
}
