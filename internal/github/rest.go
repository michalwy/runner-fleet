package github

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
)

// rest is the small part of GitHub's REST API that the scale set client does not cover.
type rest struct {
	base string // https://api.github.com
	repo string // owner/name
	http *http.Client
	app  scaleset.JWTProvider

	mu           sync.Mutex
	installation int64
	token        string
	expires      time.Time
}

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Message) }

func (r *rest) send(ctx context.Context, method, path, token string, body, reply any) error {
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, content)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	req.Header.Set("User-Agent", "runner-fleet")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(b, &e) != nil || e.Message == "" {
			e.Message = strings.TrimSpace(string(b[:min(len(b), 300)]))
		}
		return &apiError{resp.StatusCode, e.Message}
	}
	if reply == nil {
		return nil
	}
	return json.Unmarshal(b, reply)
}

// findInstallation asks where the App is installed for this repository.
func (r *rest) findInstallation(ctx context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.installation != 0 {
		return r.installation, nil
	}
	app, err := r.app.Token(ctx)
	if err != nil {
		return 0, err
	}
	var reply struct {
		ID int64 `json:"id"`
	}
	err = r.send(ctx, http.MethodGet, "/repos/"+r.repo+"/installation", app, nil, &reply)
	var e *apiError
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return 0, fmt.Errorf("the GitHub App is not installed for %s", r.repo)
	}
	if err != nil {
		return 0, fmt.Errorf("installation of the GitHub App for %s: %w", r.repo, err)
	}
	r.installation = reply.ID
	return reply.ID, nil
}

func (r *rest) installationToken(ctx context.Context) (string, error) {
	id, err := r.findInstallation(ctx)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.token != "" && time.Until(r.expires) > 5*time.Minute {
		return r.token, nil
	}
	app, err := r.app.Token(ctx)
	if err != nil {
		return "", err
	}
	var reply struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", id)
	if err := r.send(ctx, http.MethodPost, path, app, nil, &reply); err != nil {
		return "", fmt.Errorf("installation token: %w", err)
	}
	r.token, r.expires = reply.Token, reply.ExpiresAt
	return r.token, nil
}

// call sends a request below /repos/{owner}/{name}.
func (r *rest) call(ctx context.Context, method, path string, body, reply any) error {
	token, err := r.installationToken(ctx)
	if err != nil {
		return err
	}
	return r.send(ctx, method, "/repos/"+r.repo+path, token, body, reply)
}
