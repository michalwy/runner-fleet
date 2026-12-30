package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// A job that only needs an answer gets it from here, without a machine: the controller registers a runner and speaks its protocol itself. Nothing of
// the job is ever run, so a workflow cannot do anything beside the controller. GitHub does not document this protocol. It is that of
// github.com/actions/runner, and github.com/supercorp-ai/superci (MIT) uses it in the same way.

// Question is a job that waits for an answer.
type Question struct {
	Job    string
	Run    int64          // the id of the workflow run; 0 if GitHub did not say it
	Inputs map[string]any // of the reusable workflow that the job is in
}

// Reply is what the job ends with.
type Reply struct {
	Outputs map[string]string
	Note    string // shown on the page of the workflow run
	Failed  bool
}

const (
	// replyTime is for the calls from the moment on when GitHub has given the job away.
	replyTime = time.Minute
	leaveTime = 10 * time.Second
	// refreshAfter is the part of a token's time after which there is a new one.
	refreshAfter = 0.75
	completions  = 3
)

// RunnerVersion returns the version of GitHub's runner that is the newest for this repository. GitHub gives no jobs to old ones.
func (r *Repository) RunnerVersion(ctx context.Context) (string, error) {
	var all []struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Filename     string `json:"filename"`
	}
	if err := r.rest.call(ctx, http.MethodGet, "/actions/runners/downloads", &all); err != nil {
		return "", fmt.Errorf("version of the runner: %w", err)
	}
	for _, one := range all {
		const before = "actions-runner-linux-x64-"
		if v, ok := strings.CutPrefix(one.Filename, before); ok && one.OS == "linux" && one.Architecture == "x64" {
			return strings.TrimSuffix(v, ".tar.gz"), nil
		}
	}
	return "", errors.New("version of the runner: GitHub's answer has none for Linux")
}

// Answer registers a runner for a label, waits for one job, however long that takes, and ends the job with the reply. It calls taken as soon as
// GitHub has given it a job, so that another runner can take its place. If the context ends before that, the runner goes.
func (r *Repository) Answer(ctx context.Context, name, label, version string, taken func(), reply func(Question) Reply) error {
	token, err := r.rest.installationToken(ctx)
	if err != nil {
		return err
	}
	var made struct {
		Runner struct {
			ID int64 `json:"id"`
		} `json:"runner"`
		Config string `json:"encoded_jit_config"`
	}
	body := map[string]any{"name": name, "runner_group_id": runnerGroup, "labels": []string{label}}
	if err := r.rest.send(ctx, http.MethodPost, "/repos/"+r.name+"/actions/runners/generate-jitconfig", token, body, &made); err != nil {
		return fmt.Errorf("register runner %s: %w", name, err)
	}
	ended := false
	defer func() {
		if ended {
			return // GitHub removes it
		}
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), leaveTime)
		defer stop()
		if err := r.rest.call(ctx, http.MethodDelete, fmt.Sprintf("/actions/runners/%d", made.Runner.ID), nil); err != nil && !isMissing(err) {
			r.log.Warn("a runner that answers jobs is not removed; GitHub does it later", "repository", r.name, "runner", name, "error", err)
		}
	}()
	a, err := newAnswerer(made.Config, version, r.rest.http)
	if err != nil {
		return err
	}
	if err := a.signIn(ctx); err != nil {
		return err
	}
	if err := a.open(ctx); err != nil {
		return err
	}
	defer a.close(ctx)
	request, err := a.next(ctx)
	if err != nil {
		return err
	}
	taken()
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), replyTime) // the job is ours, so it gets its answer
	defer stop()
	job, err := a.acquire(ctx, request)
	if err != nil {
		return err
	}
	if err := a.complete(ctx, request, job, reply(job.question())); err != nil {
		return err
	}
	ended = true
	return nil
}

// answerer is a runner without a machine.
type answerer struct {
	http                       *http.Client
	version, name, id          string
	broker, clientID, tokenURL string
	key                        *rsa.PrivateKey
	token, session             string
	refresh                    time.Time
}

func newAnswerer(config, version string, client *http.Client) (*answerer, error) {
	var parts map[string]string
	if err := decode(config, &parts); err != nil {
		return nil, err
	}
	var about struct {
		AgentID     json.RawMessage `json:"AgentId"` // a number, or a text with one
		AgentName   string          `json:"AgentName"`
		ServerURLV2 string          `json:"ServerUrlV2"`
	}
	var credentials struct {
		Data struct {
			ClientID         string `json:"clientId"`
			AuthorizationURL string `json:"authorizationUrl"`
		} `json:"Data"`
	}
	var k struct {
		Modulus  string `json:"modulus"`
		Exponent string `json:"exponent"`
		D        string `json:"d"`
		P        string `json:"p"`
		Q        string `json:"q"`
	}
	for _, part := range []struct {
		name string
		to   any
	}{{".runner", &about}, {".credentials", &credentials}, {".credentials_rsaparams", &k}} {
		if err := decode(parts[part.name], part.to); err != nil {
			return nil, fmt.Errorf("%s: %w", part.name, err)
		}
	}
	if about.ServerURLV2 == "" || credentials.Data.ClientID == "" || credentials.Data.AuthorizationURL == "" {
		return nil, errors.New("the configuration of the runner lacks an address or its client")
	}
	number := func(s string) *big.Int {
		b, _ := base64.StdEncoding.DecodeString(s) // Validate finds what is wrong
		return new(big.Int).SetBytes(b)
	}
	key := &rsa.PrivateKey{
		PublicKey: rsa.PublicKey{N: number(k.Modulus), E: int(number(k.Exponent).Int64())}, D: number(k.D), Primes: []*big.Int{number(k.P), number(k.Q)},
	}
	if err := key.Validate(); err != nil {
		return nil, errors.New("the key of the runner is not valid")
	}
	key.Precompute()
	return &answerer{
		http: client, version: version, name: about.AgentName, id: strings.Trim(string(about.AgentID), `"`), broker: about.ServerURLV2,
		clientID: credentials.Data.ClientID, tokenURL: credentials.Data.AuthorizationURL, key: key,
	}, nil
}

// decode never says anything about the content, which is secret.
func decode(text string, to any) error {
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return errors.New("the configuration of the runner is not base64")
	}
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), to); err != nil {
		return errors.New("the configuration of the runner is not JSON")
	}
	return nil
}

func (a *answerer) signIn(ctx context.Context) error {
	now := time.Now()
	assertion, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": a.clientID, "sub": a.clientID, "aud": a.tokenURL, "nbf": now.Unix(), "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "jti": uuid.NewString(),
	}).SignedString(a.key)
	if err != nil {
		return err
	}
	form := url.Values{
		"grant_type": {"client_credentials"}, "client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var got struct {
		Token   string  `json:"access_token"`
		Seconds float64 `json:"expires_in"`
	}
	if err := a.do(req, &got); err != nil {
		return fmt.Errorf("sign the runner in: %w", err)
	}
	if got.Seconds <= 0 {
		got.Seconds = time.Hour.Seconds()
	}
	a.token, a.refresh = got.Token, now.Add(time.Duration(got.Seconds*refreshAfter*float64(time.Second)))
	return nil
}

func (a *answerer) open(ctx context.Context) error {
	var got struct {
		SessionID     string `json:"sessionId"`
		EncryptionKey struct {
			Value string `json:"value"`
		} `json:"encryptionKey"`
	}
	err := a.call(ctx, http.MethodPost, below(a.broker, "session"), a.token, map[string]any{
		"sessionId": uuid.Nil.String(), "ownerName": a.name, "useFipsEncryption": false,
		"agent": map[string]any{
			"id": json.Number(a.id), "name": a.name, "version": a.version, "osDescription": "runner-fleet", "ephemeral": true, "status": "online",
			"provisioningState": "Provisioned",
		},
	}, &got)
	if err != nil {
		return fmt.Errorf("open the session of the runner: %w", err)
	}
	if got.EncryptionKey.Value != "" {
		return errors.New("GitHub would encrypt the messages of the runner's session")
	}
	a.session = got.SessionID
	return nil
}

func (a *answerer) close(ctx context.Context) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), leaveTime)
	defer stop()
	_ = a.call(ctx, http.MethodDelete, below(a.broker, "session")+"?"+url.Values{"sessionId": {a.session}}.Encode(), a.token, nil, nil) // GitHub notices it anyway
}

type jobRequest struct {
	ID      string `json:"runner_request_id"`
	URL     string `json:"run_service_url"`
	Billing string `json:"billing_owner_id"`
}

func (a *answerer) query(status string) string {
	return "?" + url.Values{
		"sessionId": {a.session}, "status": {status}, "runnerVersion": {a.version}, "os": {"Linux"}, "architecture": {"X64"}, "disableUpdate": {"true"},
	}.Encode()
}

// next waits for a job.
func (a *answerer) next(ctx context.Context) (request jobRequest, err error) {
	for {
		if !time.Now().Before(a.refresh) {
			if err := a.signIn(ctx); err != nil {
				return request, err
			}
		}
		var m struct {
			Type string `json:"messageType"`
			Body string `json:"body"`
		}
		asked := time.Now()
		if err := a.call(ctx, http.MethodGet, below(a.broker, "message")+a.query("Online"), a.token, nil, &m); err != nil {
			return request, fmt.Errorf("wait for a job: %w", err)
		}
		switch m.Type {
		case "":
			if time.Since(asked) < time.Second && !wait(ctx, time.Second) { // it should have been a long poll
				return request, ctx.Err()
			}
		case "ForceTokenRefresh":
			a.refresh = time.Time{}
		case "BrokerMigration":
			var to struct {
				URL string `json:"brokerBaseUrl"`
			}
			if err := json.Unmarshal([]byte(m.Body), &to); err != nil || to.URL == "" {
				return request, errors.New("GitHub sent the runner to no other address")
			}
			a.broker = to.URL
		case "RunnerJobRequest":
			if err := json.Unmarshal([]byte(m.Body), &request); err != nil {
				return request, errors.New("the message about the job is not readable")
			}
			// Without it GitHub only gives the job away again, later.
			_ = a.call(ctx, http.MethodPost, below(a.broker, "acknowledge")+a.query("Busy"), a.token, map[string]any{"runnerRequestId": request.ID}, nil)
			return request, nil
		default:
			return request, fmt.Errorf("GitHub sent the runner a message of the kind %q", m.Type)
		}
	}
}

type jobMessage struct {
	JobID string `json:"jobId"`
	Name  string `json:"jobDisplayName"`
	Plan  struct {
		ID string `json:"planId"`
	} `json:"plan"`
	Context   map[string]any `json:"contextData"`
	Resources struct {
		Endpoints []struct {
			Name          string `json:"name"`
			URL           string `json:"url"`
			Authorization struct {
				Parameters struct {
					AccessToken string `json:"AccessToken"`
				} `json:"parameters"`
			} `json:"authorization"`
		} `json:"endpoints"`
	} `json:"resources"`
}

func (m jobMessage) question() Question {
	q := Question{Job: m.Name}
	q.Inputs, _ = plain(m.Context["inputs"]).(map[string]any)
	if about, ok := plain(m.Context["github"]).(map[string]any); ok {
		_, _ = fmt.Sscan(fmt.Sprint(about["run_id"]), &q.Run)
	}
	return q
}

func (a *answerer) acquire(ctx context.Context, request jobRequest) (m jobMessage, err error) {
	body := map[string]any{"jobMessageId": request.ID, "runnerOS": "Linux"}
	if request.Billing != "" {
		body["billingOwnerId"] = request.Billing
	}
	if err := a.call(ctx, http.MethodPost, below(request.URL, "acquirejob"), a.token, body, &m); err != nil {
		return m, fmt.Errorf("take the job: %w", err)
	}
	return m, nil
}

func (a *answerer) complete(ctx context.Context, request jobRequest, m jobMessage, reply Reply) error {
	outputs := map[string]any{}
	for name, value := range reply.Outputs {
		outputs[name] = map[string]any{"value": value, "isSecret": false}
	}
	conclusion, level := "succeeded", "notice"
	if reply.Failed {
		conclusion, level = "failed", "failure"
	}
	body := map[string]any{
		"planId": m.Plan.ID, "jobId": m.JobID, "conclusion": conclusion, "outputs": outputs, "stepResults": []any{},
		"annotations": []any{map[string]any{"level": level, "title": "runner-fleet", "message": reply.Note}},
	}
	if request.Billing != "" {
		body["billingOwnerId"] = request.Billing
	}
	for _, e := range m.Resources.Endpoints {
		if !strings.EqualFold(e.Name, "SystemVssConnection") {
			continue
		}
		for try := 1; ; try++ {
			err := a.call(ctx, http.MethodPost, below(e.URL, "completejob"), e.Authorization.Parameters.AccessToken, body, nil)
			if err == nil {
				return nil
			}
			if try == completions || !wait(ctx, time.Duration(try)*time.Second) {
				return fmt.Errorf("end the job: %w", err)
			}
		}
	}
	return errors.New("GitHub does not say where to end the job")
}

func (a *answerer) call(ctx context.Context, method, address, token string, body, to any) error {
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, content)
	if err != nil {
		return errors.New("GitHub gave the runner an address that is none")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	return a.do(req, to)
}

// do names no query in its errors, because that has the session.
func (a *answerer) do(req *http.Request, to any) error {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "runner-fleet")
	at := req.Method + " " + req.URL.Host + req.URL.Path
	resp, err := a.http.Do(req)
	if err != nil {
		if e := (*url.Error)(nil); errors.As(err, &e) {
			err = e.Err
		}
		return fmt.Errorf("%s: %w", at, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", at, err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: %w", at, &apiError{resp.StatusCode, strings.TrimSpace(string(b[:min(len(b), 300)]))})
	}
	if to == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, to); err != nil {
		return fmt.Errorf("%s: the answer is not what it should be", at)
	}
	return nil
}

// below puts a path after the last slash of an address, as GitHub's runner does.
func below(base, path string) string {
	_, rest, _ := strings.Cut(base, "://")
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		return base[:len(base)-len(rest)+i+1] + path
	}
	return base + "/" + path
}

// plain makes ordinary values of those in the message, where a list or a map has a number for its kind.
func plain(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	switch kind, _ := m["t"].(float64); kind {
	case 1:
		out := []any{}
		list, _ := m["a"].([]any)
		for _, e := range list {
			out = append(out, plain(e))
		}
		return out
	case 2:
		out := map[string]any{}
		list, _ := m["d"].([]any)
		for _, e := range list {
			if pair, _ := e.(map[string]any); pair != nil {
				if k, ok := pair["k"].(string); ok {
					out[k] = plain(pair["v"])
				}
			}
		}
		return out
	case 3:
		return m["b"]
	case 4:
		return m["n"]
	}
	return m["s"]
}
