package verda

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// API is the address of the real Verda.
const API = "https://api.verda.com/v1"

// api speaks Verda's protocol. It never repeats a call by itself, except with a new token.
type api struct {
	base   string
	http   *http.Client
	secret Secret

	mu    sync.Mutex // also while a token is fetched, so that only one is
	token string
	until time.Time
}

// Secret returns a name and its secret. It is asked each time, because files can be replaced.
type Secret func() (id, secret string, err error)

// Files reads both from files.
func Files(id, secret string) Secret {
	return func() (string, string, error) {
		a, err := os.ReadFile(id)
		if err != nil {
			return "", "", err
		}
		b, err := os.ReadFile(secret)
		if err != nil {
			return "", "", err
		}
		first, second := strings.TrimSpace(string(a)), strings.TrimSpace(string(b))
		if first == "" || second == "" {
			return "", "", fmt.Errorf("%s or %s is empty", id, secret)
		}
		return first, second, nil
	}
}

// failure is an answer that is no success.
type failure struct {
	Status  int
	Code    string
	Message string
}

func (f *failure) Error() string {
	return strings.TrimSpace(fmt.Sprintf("status %d %s: %s", f.Status, f.Code, f.Message))
}

func status(err error) int {
	var f *failure
	if errors.As(err, &f) {
		return f.Status
	}
	return 0
}

// send makes one call and returns the body of a success.
func (a *api) send(ctx context.Context, method, path, token string, body any) ([]byte, error) {
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, content)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return b, nil
	}
	f := &failure{Status: resp.StatusCode}
	var said struct {
		Code    any `json:"code"`
		Message any `json:"message"`
	}
	if json.Unmarshal(b, &said) == nil && said.Message != nil {
		f.Message = fmt.Sprint(said.Message)
		if said.Code != nil {
			f.Code = fmt.Sprint(said.Code)
		}
	} else {
		f.Message = string(b[:min(len(b), 200)])
	}
	return nil, f
}

// signIn returns a token that is valid for some seconds at least.
func (a *api) signIn(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && time.Now().Before(a.until) {
		return a.token, nil
	}
	id, secret, err := a.secret()
	if err != nil {
		return "", fmt.Errorf("credentials: %w", err)
	}
	b, err := a.send(ctx, http.MethodPost, "/oauth2/token", "", map[string]string{"grant_type": "client_credentials", "client_id": id, "client_secret": secret})
	if err != nil {
		if s := status(err); s == http.StatusBadRequest || s == http.StatusUnauthorized || s == http.StatusForbidden {
			err = fmt.Errorf("%w: %w", cloud.ErrForbidden, err)
		}
		return "", fmt.Errorf("access token: %w", err)
	}
	var t struct {
		Token string `json:"access_token"`
		For   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(b, &t); err != nil || t.Token == "" {
		return "", errors.New("access token: there is none in the answer")
	}
	a.token, a.until = t.Token, time.Now().Add(time.Duration(t.For)*time.Second-time.Minute)
	return a.token, nil
}

// call signs in and makes one call. The answer goes into to, if that is not nil.
func (a *api) call(ctx context.Context, method, path string, body, to any) error {
	b, err := a.raw(ctx, method, path, body)
	if err != nil || to == nil || len(bytes.TrimSpace(b)) == 0 {
		return err
	}
	if err := json.Unmarshal(b, to); err != nil {
		return fmt.Errorf("the answer to %s %s: %w", method, path, err)
	}
	return nil
}

func (a *api) raw(ctx context.Context, method, path string, body any) ([]byte, error) {
	for again := false; ; again = true {
		token, err := a.signIn(ctx)
		if err != nil {
			return nil, err
		}
		b, err := a.send(ctx, method, path, token, body)
		switch s := status(err); {
		case s == http.StatusUnauthorized && !again: // the token has ended early, and nothing was done
			a.mu.Lock()
			if a.token == token {
				a.token = ""
			}
			a.mu.Unlock()
			continue
		case s == http.StatusUnauthorized || s == http.StatusForbidden:
			err = fmt.Errorf("%w: %w", cloud.ErrForbidden, err)
		}
		return b, err
	}
}

type tag struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

type tags []tag

func (t tags) get(key string) string {
	for _, one := range t {
		if one.Key == key {
			return one.Value
		}
	}
	return ""
}

type instance struct {
	ID       string    `json:"id"`
	Hostname string    `json:"hostname"`
	Status   string    `json:"status"`
	Created  time.Time `json:"created_at"`
	Type     string    `json:"instance_type"`
	Location string    `json:"location"`
	Spot     bool      `json:"is_spot"`
	OSVolume *string   `json:"os_volume_id"`
	Tags     tags      `json:"tags"`
}

type osVolume struct {
	Name              string `json:"name"`
	Size              int    `json:"size"`
	OnSpotDiscontinue string `json:"on_spot_discontinue,omitempty"`
	Tags              tags   `json:"tags"`
}

type newInstance struct {
	Type              string   `json:"instance_type"`
	Image             string   `json:"image"`
	Hostname          string   `json:"hostname"`
	Description       string   `json:"description"`
	Location          string   `json:"location_code"`
	Spot              bool     `json:"is_spot"`
	SpotMinCommitment bool     `json:"spot_min_commitment,omitempty"`
	SSHKeys           []string `json:"ssh_key_ids"`
	StartupScript     string   `json:"startup_script"`
	OSVolume          osVolume `json:"os_volume"`
	Tags              tags     `json:"tags"`
}

// create asks for an instance and returns its id.
func (a *api) create(ctx context.Context, n newInstance) (string, error) {
	b, err := a.raw(ctx, http.MethodPost, "/instances", n)
	if err != nil {
		return "", err
	}
	return bareID(b)
}

// bareID reads the answer to an order, which is the id alone. Verda's own libraries also expect an object.
func bareID(b []byte) (string, error) {
	var i struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &i) == nil && i.ID != "" {
		return i.ID, nil
	}
	id := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if id == "" || strings.ContainsAny(id, " {}<>/") {
		return "", errors.New("there is no id in the answer")
	}
	return id, nil
}

func (a *api) instance(ctx context.Context, id string) (i instance, err error) {
	err = a.call(ctx, http.MethodGet, "/instances/"+url.PathEscape(id), nil, &i)
	return i, err
}

func (a *api) instances(ctx context.Context) (all []instance, err error) {
	err = a.call(ctx, http.MethodGet, "/instances", nil, &all)
	return all, err
}

// deleteInstance deletes an instance for ever, with its first disk. No error if it is gone.
func (a *api) deleteInstance(ctx context.Context, i instance) error {
	order := map[string]any{"action": "delete", "id": []string{i.ID}, "delete_permanently": true}
	if i.OSVolume != nil && *i.OSVolume != "" { // without volumes in the order, it is the first disk alone
		order["volume_ids"] = []string{*i.OSVolume}
	}
	var results []struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Code   int    `json:"statusCode"`
	}
	err := a.call(ctx, http.MethodPut, "/instances", order, &results)
	if status(err) == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	for _, r := range results {
		if r.Code == http.StatusNotFound {
			continue
		}
		if r.Status == "error" || r.Error != "" || r.Code >= 400 {
			return &failure{Status: r.Code, Code: r.Status, Message: r.Error}
		}
	}
	return nil
}

type sshKey struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (a *api) sshKeys(ctx context.Context) (all []sshKey, err error) {
	err = a.call(ctx, http.MethodGet, "/sshkeys", nil, &all)
	return all, err
}

// addSSHKey takes the public half and returns the id.
func (a *api) addSSHKey(ctx context.Context, name, public string) (string, error) {
	b, err := a.raw(ctx, http.MethodPost, "/sshkeys", map[string]string{"name": name, "key": public})
	if err != nil {
		return "", err
	}
	return bareID(b)
}

type volume struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Created   time.Time `json:"created_at"`
	Instance  *string   `json:"instance_id"`
	Permanent bool      `json:"is_permanently_deleted"` // of one in the trash
	Tags      tags      `json:"tags"`
}

func (a *api) volumes(ctx context.Context, path string) (all []volume, err error) {
	err = a.call(ctx, http.MethodGet, path, nil, &all)
	return all, err
}

func (a *api) deleteVolume(ctx context.Context, id string) error {
	err := a.call(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(id), map[string]bool{"is_permanent": true}, nil)
	if status(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// balance is what is left of the money that was paid in, in the currency of the account.
func (a *api) balance(ctx context.Context) (amount float64, currency string, err error) {
	var b struct {
		Amount   *number `json:"amount"`
		Currency string  `json:"currency"`
	}
	if err := a.call(ctx, http.MethodGet, "/balance", nil, &b); err != nil {
		return 0, "", err
	}
	if b.Amount == nil {
		return 0, "", errors.New("there is no amount in the answer")
	}
	return float64(*b.Amount), b.Currency, nil
}

// inStock tells whether there is room for a type of machine now.
func (a *api) inStock(ctx context.Context, m cloud.Machine) (bool, error) {
	var all []struct {
		Location string   `json:"location_code"`
		Types    []string `json:"availabilities"`
	}
	if err := a.call(ctx, http.MethodGet, "/instance-availability?isSpot="+strconv.FormatBool(m.Spot), nil, &all); err != nil {
		return false, err
	}
	for _, l := range all {
		if l.Location != m.Zone {
			continue
		}
		for _, t := range l.Types {
			if t == m.Type {
				return true, nil
			}
		}
	}
	return false, nil
}

// number is one that Verda writes as a number or as text.
type number float64

// UnmarshalJSON reads either.
func (n *number) UnmarshalJSON(b []byte) error {
	text := strings.Trim(string(b), `"`)
	if text == "null" || text == "" {
		return nil
	}
	v, err := strconv.ParseFloat(text, 64)
	*n = number(v)
	return err
}
