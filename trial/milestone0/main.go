// Command milestone0 tries the assumptions of the design against the real GitHub and one real VM. See README.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/actions/scaleset"
	"golang.org/x/oauth2/google"
)

const (
	runLimit     = 75 * time.Minute
	thirdLimit   = 20 * time.Minute // one question only
	cleanupLimit = 6 * time.Minute
)

func main() {
	if err := start(); err != nil {
		fmt.Fprintln(os.Stderr, "milestone0:", err)
		os.Exit(1)
	}
}

func start() error {
	if len(os.Args) != 2 || !slices.Contains([]string{"first", "second", "third", "cleanup"}, os.Args[1]) {
		return errors.New("usage: milestone0 first|second|third|cleanup")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t, err := fromEnvironment(ctx)
	if err != nil {
		return err
	}
	if os.Args[1] != "cleanup" {
		limit := runLimit
		if os.Args[1] == "third" {
			limit = thirdLimit
		}
		limited, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		err = map[string]func(context.Context) error{"first": t.first, "second": t.second, "third": t.third}[os.Args[1]](limited)
		if werr := os.WriteFile("results.json", t.rec.json(), 0o644); werr != nil {
			err = errors.Join(err, werr)
		}
		fmt.Println(string(t.rec.json()))
	}
	// Also after a signal: the VM costs money.
	cleaning, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	return errors.Join(err, wrap("cleanup", t.cleanup(cleaning)))
}

func fromEnvironment(ctx context.Context) (*trial, error) {
	var missing []error
	env := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			missing = append(missing, errors.New(name+" is not set"))
		}
		return v
	}
	repo, project, zone, subnet := env("TRIAL_REPOSITORY"), env("TRIAL_GOOGLE_PROJECT"), env("TRIAL_GOOGLE_ZONE"), env("TRIAL_GOOGLE_SUBNET")
	auth := scaleset.GitHubAppAuth{ClientID: env("TRIAL_APP_CLIENT_ID"), PrivateKey: env("TRIAL_APP_PRIVATE_KEY")}
	installation := env("TRIAL_APP_INSTALLATION_ID")
	if err := errors.Join(missing...); err != nil {
		return nil, err
	}
	var err error
	if auth.InstallationID, err = strconv.ParseInt(installation, 10, 64); err != nil {
		return nil, errors.New("TRIAL_APP_INSTALLATION_ID is not a number")
	}
	credentials, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/compute")
	if err != nil {
		return nil, fmt.Errorf("google credentials: %w", err)
	}
	return newTrial(settings{
		web: "https://github.com", api: "https://api.github.com", repo: repo, auth: auth,
		cloud: &compute{
			base: "https://compute.googleapis.com/compute/v1", project: project, zone: zone,
			tokens: credentials.TokenSource, http: &http.Client{Timeout: time.Minute},
		},
		subnet: subnet, rounds: 50, scale: 1, perWindow: 10, window: time.Minute,
	})
}

type settings struct {
	web, api, repo string
	auth           scaleset.GitHubAppAuth
	cloud          *compute
	subnet         string
	rounds         int
	scale          float64
	perWindow      int
	window         time.Duration
}

func newTrial(s settings) (*trial, error) {
	client, err := scaleset.NewClientWithGitHubApp(scaleset.ClientWithGitHubAppConfig{
		GitHubConfigURL: s.web + "/" + s.repo,
		GitHubAppAuth:   s.auth,
		SystemInfo:      scaleset.SystemInfo{System: "runner-fleet", Version: "trial", Subsystem: "milestone0"},
	})
	if err != nil {
		return nil, fmt.Errorf("scale set client: %w", err)
	}
	rec := newRecorder(os.Stdout)
	return &trial{
		rec:    rec,
		github: &githubREST{base: s.api, repo: s.repo, auth: s.auth, http: &http.Client{Timeout: time.Minute}},
		sets:   client,
		cloud:  s.cloud,
		mail: &mailbox{
			cloud: s.cloud, rec: rec, perWindow: s.perWindow, window: s.window,
			orders: orders{Runners: map[string]string{}},
		},
		subnet: s.subnet,
		rounds: s.rounds,
		scale:  s.scale,
	}, nil
}
