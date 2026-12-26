package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/actions/scaleset"
	"github.com/golang-jwt/jwt/v5"
)

// githubREST is the part of GitHub's REST API that the trial needs, as the installation of a GitHub App.
type githubREST struct {
	base string // https://api.github.com
	repo string // owner/name
	auth scaleset.GitHubAppAuth
	http *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Message) }

func (g *githubREST) installationToken(ctx context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.token != "" && time.Until(g.expires) > 5*time.Minute {
		return g.token, nil
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(g.auth.PrivateKey))
	if err != nil {
		return "", errors.New("the private key of the GitHub App is not a readable PEM key")
	}
	now := time.Now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    g.auth.ClientID,
		IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
		ExpiresAt: jwt.NewNumericDate(now.Add(8 * time.Minute)),
	}).SignedString(key)
	if err != nil {
		return "", err
	}
	var reply struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", g.auth.InstallationID)
	if err := g.send(ctx, http.MethodPost, path, signed, nil, &reply); err != nil {
		return "", fmt.Errorf("installation token: %w", err)
	}
	g.token, g.expires = reply.Token, reply.ExpiresAt
	return g.token, nil
}

// call sends a request below /repos/{owner}/{name}.
func (g *githubREST) call(ctx context.Context, method, path string, body, reply any) error {
	token, err := g.installationToken(ctx)
	if err != nil {
		return err
	}
	return g.send(ctx, method, "/repos/"+g.repo+path, token, body, reply)
}

func (g *githubREST) send(ctx context.Context, method, path, token string, body, reply any) error {
	h := http.Header{}
	h.Set("Accept", "application/vnd.github+json")
	h.Set("X-GitHub-Api-Version", "2026-03-10")
	return sendJSON(ctx, g.http, method, g.base+path, token, h, body, reply)
}

func sendJSON(ctx context.Context, c *http.Client, method, url, token string, h http.Header, body, reply any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return err
	}
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &apiError{resp.StatusCode, errorMessage(b)}
	}
	if reply == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, reply)
}

// errorMessage takes the message out of an error of GitHub ({"message"}) or Google ({"error":{"message"}}).
func errorMessage(b []byte) string {
	var e struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Message+e.Error.Message != "" {
		return e.Message + e.Error.Message
	}
	return strings.TrimSpace(string(b[:min(len(b), 300)]))
}

type job struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	RunnerName  string    `json:"runner_name"`
	RunAttempt  int       `json:"run_attempt"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

type run struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunAttempt int    `json:"run_attempt"`
}

func (g *githubREST) dispatch(ctx context.Context, workflow string, inputs map[string]string) (int64, error) {
	var reply struct {
		RunID int64 `json:"workflow_run_id"`
	}
	err := g.call(ctx, http.MethodPost, "/actions/workflows/"+workflow+"/dispatches",
		map[string]any{"ref": "main", "inputs": inputs}, &reply)
	if err == nil && reply.RunID == 0 {
		err = errors.New("GitHub did not say which run it created")
	}
	return reply.RunID, err
}

func (g *githubREST) run(ctx context.Context, id int64) (run, error) {
	var r run
	return r, wrap("run", g.call(ctx, http.MethodGet, fmt.Sprintf("/actions/runs/%d", id), nil, &r))
}

// jobs returns the jobs of the newest attempt by name.
func (g *githubREST) jobs(ctx context.Context, runID int64) (map[string]job, error) {
	var reply struct {
		Jobs []job `json:"jobs"`
	}
	path := fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=100", runID)
	if err := g.call(ctx, http.MethodGet, path, nil, &reply); err != nil {
		return nil, fmt.Errorf("jobs: %w", err)
	}
	byName := map[string]job{}
	for _, j := range reply.Jobs {
		byName[j.Name] = j
	}
	return byName, nil
}

func (g *githubREST) rerunJob(ctx context.Context, jobID int64) error {
	return g.call(ctx, http.MethodPost, fmt.Sprintf("/actions/jobs/%d/rerun", jobID), nil, nil)
}

func (g *githubREST) cancel(ctx context.Context, runID int64) error {
	return g.call(ctx, http.MethodPost, fmt.Sprintf("/actions/runs/%d/cancel", runID), nil, nil)
}

type runnerInfo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (g *githubREST) runners(ctx context.Context) ([]runnerInfo, error) {
	var reply struct {
		Runners []runnerInfo `json:"runners"`
	}
	return reply.Runners, wrap("runners", g.call(ctx, http.MethodGet, "/actions/runners?per_page=100", nil, &reply))
}

func (g *githubREST) removeRunner(ctx context.Context, id int64) error {
	return g.call(ctx, http.MethodDelete, fmt.Sprintf("/actions/runners/%d", id), nil, nil)
}

func (g *githubREST) isPrivate(ctx context.Context) (bool, error) {
	var reply struct {
		Private bool `json:"private"`
	}
	err := g.call(ctx, http.MethodGet, "", nil, &reply)
	return reply.Private, wrap("repository", err)
}

func wrap(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}
