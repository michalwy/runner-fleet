// Package github is the only place that knows GitHub. The scale set client is a public preview, so nothing outside of this
// package sees its types.
package github

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"crypto/rsa"

	"github.com/actions/scaleset"

	"github.com/michalwy/runner-fleet/internal/status"
)

// ErrTaken means that somebody else listens to the scale set. It can also be an earlier session of this controller, until GitHub
// notices that it has ended.
var ErrTaken = errors.New("another controller listens to the scale set")

// ErrBusy means that a runner has a job, so GitHub does not remove it.
var ErrBusy = errors.New("the runner has a job")

// ErrNotInstalled means that the GitHub App may not see a repository, or that there is no such repository.
var ErrNotInstalled = errors.New("the GitHub App is not installed")

// freshAfter is how long the last number of wanted runners is believed when no news comes. A number that is too high would create
// VMs for nothing, again and again.
const freshAfter = 10 * time.Minute

// openTime is how long the answer to a new session is awaited after nobody wants the session any more, only to close it. closeTime is for that.
// Together they are shorter than the 30 seconds that Kubernetes gives a program to end.
const (
	openTime  = 15 * time.Second
	closeTime = 10 * time.Second
)

// runnerGroup is the default group, the only one that a repository of a personal account has.
const runnerGroup = 1

// App says who the controller is.
type App struct {
	ID  int64
	Key []byte // PEM
}

// Check finds a key that cannot work before anybody asks GitHub.
func (a App) Check() error {
	_, err := parseKey(a.Key)
	return err
}

// Repository is one repository with the rights of the App.
type Repository struct {
	name   string
	rest   *rest
	client *scaleset.Client
	log    *slog.Logger
}

// Address says where GitHub is.
type Address struct{ Web, API string }

// Public is github.com.
var Public = Address{"https://github.com", "https://api.github.com"}

// Open finds the installation of the App for a repository (owner/name).
func Open(ctx context.Context, at Address, app App, name string, client *http.Client, log *slog.Logger) (*Repository, error) {
	key, err := parseKey(app.Key)
	if err != nil {
		return nil, err
	}
	id := strconv.FormatInt(app.ID, 10)
	provider := &scaleset.SignerJWTProvider{ClientID: id, Signer: key}
	r := &rest{base: at.API, repo: name, http: client, app: provider}
	installation, err := r.findInstallation(ctx)
	if err != nil {
		return nil, err
	}
	c, err := scaleset.NewClientWithGitHubApp(scaleset.ClientWithGitHubAppConfig{
		GitHubConfigURL: at.Web + "/" + name,
		GitHubAppAuth:   scaleset.GitHubAppAuth{ClientID: id, InstallationID: installation, PrivateKey: string(app.Key)},
		SystemInfo:      scaleset.SystemInfo{System: "runner-fleet", Subsystem: "controller"},
	}, scaleset.WithHTTPClient(client),
		// Who calls it tries again anyway. While the client waits to repeat a request for its token, all other calls wait too.
		scaleset.WithRetry(scaleset.RetryConfig{}))
	if err != nil {
		return nil, fmt.Errorf("scale set client: %w", err)
	}
	return &Repository{name: name, rest: r, client: c, log: log}, nil
}

// parseKey never says anything about the content of the key.
func parseKey(b []byte) (*rsa.PrivateKey, error) {
	bad := errors.New("the private key of the GitHub App is not a readable PEM key")
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, bad
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if key, ok := key.(*rsa.PrivateKey); ok {
			return key, nil
		}
	}
	return nil, bad
}

// IsPrivate asks whether strangers can see the repository, and so run code on the VMs with a pull request.
func (r *Repository) IsPrivate(ctx context.Context) (bool, error) {
	var reply struct {
		Private bool `json:"private"`
	}
	if err := r.rest.call(ctx, http.MethodGet, "", &reply); err != nil {
		return false, fmt.Errorf("repository %s: %w", r.name, err)
	}
	return reply.Private, nil
}

// ScaleSet is where the jobs of one profile arrive.
type ScaleSet struct {
	client *scaleset.Client
	log    *slog.Logger
	name   string
	id     int
	born   time.Time

	mu       sync.Mutex
	capacity int
	wake     context.CancelFunc // breaks off the long poll
	answered time.Time
}

// Answered is when GitHub last answered a long poll, also without news.
func (s *ScaleSet) Answered() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.answered
}

// Created is when the scale set was created, or zero if GitHub did not say it.
func (s *ScaleSet) Created() time.Time { return s.born }

// ScaleSet finds a scale set by its name, which is the label in runs-on, or creates it.
func (r *Repository) ScaleSet(ctx context.Context, name string) (*ScaleSet, error) {
	all, err := r.client.ListRunnerScaleSets(ctx, runnerGroup)
	if err != nil {
		return nil, fmt.Errorf("scale sets of %s: %w", r.name, err)
	}
	s := &ScaleSet{client: r.client, name: name, log: r.log}
	for _, old := range all {
		if old.Name == name {
			s.id, s.born = old.ID, old.CreatedOn
			return s, nil
		}
	}
	created, err := r.client.CreateRunnerScaleSet(ctx, &scaleset.RunnerScaleSet{
		Name: name, RunnerGroupID: runnerGroup, RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
	})
	if err != nil {
		return nil, fmt.Errorf("create scale set %s of %s: %w", name, r.name, err)
	}
	s.id, s.born = created.ID, created.CreatedOn
	return s, nil
}

// NewRunner registers a runner that is good for one job.
func (s *ScaleSet) NewRunner(ctx context.Context, name string) (id int64, config string, err error) {
	jit, err := s.client.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: name}, s.id)
	if err != nil {
		return 0, "", fmt.Errorf("configuration of runner %s: %w", name, err)
	}
	if jit.Runner == nil || jit.EncodedJITConfig == "" {
		return 0, "", fmt.Errorf("configuration of runner %s: GitHub's answer has none", name)
	}
	return int64(jit.Runner.ID), jit.EncodedJITConfig, nil
}

// RemoveRunner takes a runner away from GitHub, so that it gets no job any more. It fails with ErrBusy if it has one. That makes
// it safe to delete a VM: GitHub gives jobs to runners at any moment, and only GitHub knows for certain.
func (s *ScaleSet) RemoveRunner(ctx context.Context, id int64) error {
	err := s.client.RemoveRunner(ctx, id)
	switch {
	case err == nil, errors.Is(err, scaleset.RunnerNotFoundError), errors.Is(err, scaleset.NotFoundError):
		return nil
	case errors.Is(err, scaleset.JobStillRunningError):
		return ErrBusy
	default:
		return fmt.Errorf("remove runner %d: %w", id, err)
	}
}

// Update is news from GitHub.
type Update struct {
	Wanted   int // runners that the scale set needs, for waiting and running jobs together
	Running  int // jobs of these that have a runner
	Started  []Started
	Finished []Finished
}

// Job is one job of a workflow run.
type Job struct {
	Name string
	Run  int64 // the id of the workflow run
}

// Started is a job that a runner has got.
type Started struct {
	Runner string
	Job    Job
	At     time.Time // when it got the runner; zero if GitHub does not say it
	Wait
	Trigger status.Trigger
}

// Wait is how long a job waited for its runner. GitHub's messages do not say when it was queued, although they have a place for it, only
// when it was given to the scale set. That is later if the scale set had no room or if no runner came for 5 minutes.
type Wait struct {
	Waited  time.Duration // 0 if it is not known; Repository.Queued helps then
	AtLeast time.Duration
}

func waitOf(m scaleset.JobMessageBase) (w Wait) {
	if !m.RunnerAssignTime.IsZero() && !m.QueueTime.IsZero() {
		w.Waited = max(0, m.RunnerAssignTime.Sub(m.QueueTime))
	}
	if !m.RunnerAssignTime.IsZero() && !m.ScaleSetAssignTime.IsZero() {
		w.AtLeast = max(0, m.RunnerAssignTime.Sub(m.ScaleSetAssignTime))
	}
	return w
}

// Finished is a job that ended.
type Finished struct {
	Runner string
	Job    Job
	Result string
	Began  time.Time // when it got the runner; zero if GitHub does not say it
	At     time.Time
	Ran    time.Duration // 0 if GitHub does not say it
	Wait
	Trigger status.Trigger
}

// triggerOf reads the reference of the workflow, such as example/app/.github/workflows/ci.yml@refs/pull/12/merge. A workflow of another repository has one
// of its own.
func triggerOf(m scaleset.JobMessageBase) status.Trigger {
	t := status.Trigger{Event: m.EventName}
	file, ref, _ := strings.Cut(m.JobWorkflowRef, "@refs/")
	if own := m.OwnerName + "/" + m.RepositoryName + "/"; len(file) < len(own) || !strings.EqualFold(file[:len(own)], own) {
		return t
	}
	kind, name, _ := strings.Cut(ref, "/")
	switch {
	case kind == "pull" && t.ForPR():
		number, _, _ := strings.Cut(name, "/")
		t.PR, _ = strconv.Atoi(number)
	case kind == "heads" || kind == "tags":
		if of := status.TriggerOf(m.EventName, name); !of.ForPR() || of.PR != 0 { // otherwise it is where the pull request goes to
			t = of
		}
	}
	return t
}

// SetCapacity changes how many jobs GitHub may assign. It arrives at once, not after the current long poll.
func (s *ScaleSet) SetCapacity(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n == s.capacity {
		return
	}
	s.capacity = n
	if s.wake != nil {
		s.wake()
	}
}

// Listen hands over news until the context ends or something fails. GitHub allows one listener for each scale set, so a
// second controller fails here and does nothing.
func (s *ScaleSet) Listen(ctx context.Context, handle func(Update)) error {
	for {
		if err := s.listenOnce(ctx, handle); err != nil {
			return err
		}
	}
}

// open makes a session. If the context ends meanwhile, GitHub makes the session all the same, and without the answer nobody could close it. Then
// it would keep every controller out until GitHub forgets it. So the answer is still awaited.
func (s *ScaleSet) open(ctx context.Context) (*scaleset.MessageSessionClient, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	opening, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		if wait(opening, openTime) {
			cancel()
		}
	})()
	return s.client.MessageSessionClient(opening, s.id, "runner-fleet", scaleset.WithRetry(scaleset.DefaultRetryConfig()))
}

// wait tells whether the time has passed before the context ended.
func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// listenOnce opens a session, which starts with fresh numbers. It returns nil when these are too old.
func (s *ScaleSet) listenOnce(ctx context.Context, handle func(Update)) error {
	session, err := s.open(ctx)
	if err != nil {
		if errors.Is(err, scaleset.ConflictError) {
			return fmt.Errorf("%w %s: %w", ErrTaken, s.name, err)
		}
		return fmt.Errorf("session of scale set %s: %w", s.name, err)
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTime)
		defer cancel()
		if err := session.Close(closing); err != nil {
			s.log.Warn("session not closed; GitHub refuses the next one for a while", "scale_set", s.name, "error", err)
		}
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	wanted, news := 0, time.Now()
	s.mu.Lock()
	s.answered = news
	s.mu.Unlock()
	if first := session.Session().Statistics; first != nil {
		wanted = first.TotalAssignedJobs
		handle(Update{Wanted: wanted, Running: first.TotalRunningJobs})
	}
	for last := 0; ; {
		s.mu.Lock()
		poll, cancel := context.WithCancel(ctx)
		s.wake = cancel
		capacity := s.capacity
		s.mu.Unlock()
		m, err := session.GetMessage(poll, last, capacity)
		broken := poll.Err() != nil
		cancel()
		if err == nil {
			s.mu.Lock()
			s.answered = time.Now()
			s.mu.Unlock()
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && broken, err == nil && m == nil:
			if wanted > 0 && time.Since(news) >= freshAfter {
				return nil
			}
			continue // the capacity changed, or there was no news
		case err != nil:
			return fmt.Errorf("messages of scale set %s: %w", s.name, err)
		}
		last, news = m.MessageID, time.Now()
		if m.Statistics != nil {
			wanted = m.Statistics.TotalAssignedJobs
		}
		if err := s.take(ctx, session, m, handle); err != nil {
			return fmt.Errorf("message of scale set %s: %w", s.name, err)
		}
	}
}

func (s *ScaleSet) take(ctx context.Context, session *scaleset.MessageSessionClient, m *scaleset.RunnerScaleSetMessage, handle func(Update)) error {
	var offered []int64
	for _, j := range m.JobAvailableMessages {
		offered = append(offered, j.RunnerRequestID)
	}
	if len(offered) > 0 {
		if _, err := session.AcquireJobs(ctx, offered); err != nil {
			return fmt.Errorf("acquire: %w", err)
		}
	}
	if m.Statistics != nil {
		u := Update{Wanted: m.Statistics.TotalAssignedJobs, Running: m.Statistics.TotalRunningJobs}
		for _, j := range m.JobStartedMessages {
			u.Started = append(u.Started, Started{
				Runner: j.RunnerName, Job: Job{j.JobDisplayName, j.WorkflowRunID}, At: j.RunnerAssignTime, Wait: waitOf(j.JobMessageBase),
				Trigger: triggerOf(j.JobMessageBase),
			})
		}
		for _, j := range m.JobCompletedMessages {
			if j.RunnerName != "" { // without one it was withdrawn or cancelled before it started
				f := Finished{
					Runner: j.RunnerName, Job: Job{j.JobDisplayName, j.WorkflowRunID}, Result: j.Result,
					Began: j.RunnerAssignTime, At: j.FinishTime, Wait: waitOf(j.JobMessageBase), Trigger: triggerOf(j.JobMessageBase),
				}
				if !f.Began.IsZero() && !f.At.IsZero() {
					f.Ran = max(0, f.At.Sub(f.Began))
				}
				u.Finished = append(u.Finished, f)
			}
		}
		handle(u)
	}
	return session.DeleteMessage(context.WithoutCancel(ctx), m.MessageID)
}
