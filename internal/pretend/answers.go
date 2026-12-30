package pretend

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// answers serves the protocol of a runner without a scale set, for jobs that only need an answer. The runner has the key of the App.
func (g *GitHub) answers(mux *http.ServeMux, answer func(pattern string, f func(r *http.Request) (int, any))) {
	const repo = "/api/v3/repos/example/{name}/actions/runners"
	block, _ := pem.Decode(AppKey())
	key, _ := x509.ParsePKCS1PrivateKey(block.Bytes)
	answer("GET "+repo+"/downloads", func(*http.Request) (int, any) {
		return 200, []any{
			map[string]any{"os": "osx", "architecture": "x64", "filename": "actions-runner-osx-x64-2.400.1.tar.gz"},
			map[string]any{"os": "linux", "architecture": "x64", "filename": "actions-runner-linux-x64-2.400.1.tar.gz"},
		}
	})
	answer("POST "+repo+"/generate-jitconfig", func(r *http.Request) (int, any) {
		asked := read[struct {
			Name   string
			Labels []string
		}](r)
		n := &ghRunner{id: g.id(), name: asked.Name, label: asked.Labels[0], set: &set{repo: "example/" + r.PathValue("name")}}
		g.runners[n.id] = n
		return 201, map[string]any{"runner": map[string]any{"id": n.id, "name": n.name}, "encoded_jit_config": g.runnerConfig(n, key)}
	})
	answer("DELETE "+repo+"/{runner}", func(r *http.Request) (int, any) {
		n := g.runners[number(r, "runner")]
		switch {
		case n == nil:
			return 404, map[string]any{"message": "Not Found"}
		case n.job != nil:
			return 422, map[string]any{"message": "the runner is running a job"}
		}
		delete(g.runners, n.id)
		return 204, nil
	})
	answer("POST /answers/token", func(r *http.Request) (int, any) {
		claims := jwt.MapClaims{}
		_, err := jwt.ParseWithClaims(r.FormValue("client_assertion"), claims, func(*jwt.Token) (any, error) { return &key.PublicKey, nil })
		if err != nil || claims["aud"] != g.URL+"/answers/token" {
			return 401, map[string]any{"error": "invalid_client"}
		}
		return 200, map[string]any{"access_token": fmt.Sprint("runner-", claims["iss"], "-", time.Now().Add(50*time.Minute).Unix()), "expires_in": 3000}
	})
	// who finds the runner by its token.
	who := func(r *http.Request) *ghRunner {
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer runner-"), "-")
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		if until, _ := strconv.ParseInt(parts[len(parts)-1], 10, 64); time.Now().Unix() >= until {
			return nil
		}
		return g.runners[id]
	}
	answer("POST /answers/broker/session", func(r *http.Request) (int, any) {
		n := who(r)
		if n == nil || n.used {
			return 401, nil
		}
		n.used, n.session = true, true
		return 200, map[string]any{"sessionId": fmt.Sprint("session-", n.id)}
	})
	answer("DELETE /answers/broker/session", func(r *http.Request) (int, any) {
		if n := who(r); n != nil {
			n.session = false
		}
		return 200, nil
	})
	mux.HandleFunc("GET /answers/broker/message", func(w http.ResponseWriter, r *http.Request) {
		g.Lock()
		defer g.Unlock()
		end := time.NewTimer(pollTime)
		defer end.Stop()
		for {
			n := who(r)
			if n == nil || !n.session {
				respond(w, http.StatusUnauthorized, nil)
				return
			}
			for _, j := range g.jobs {
				if n.job == nil && j.Status == "queued" && j.Label == n.label && j.Repo == n.set.repo {
					n.job, j.Status, j.Started, j.Runner = j, "running", time.Now(), n.name
					g.change()
					body, _ := json.Marshal(map[string]any{"runner_request_id": strconv.FormatInt(j.ID, 10), "run_service_url": g.URL + "/answers/run/", "billing_owner_id": "7"})
					respond(w, 200, map[string]any{"messageType": "RunnerJobRequest", "body": string(body)})
					return
				}
			}
			if !g.wait(r.Context(), end.C) {
				respond(w, http.StatusAccepted, nil)
				return
			}
		}
	})
	answer("POST /answers/broker/acknowledge", func(*http.Request) (int, any) { return 200, nil })
	answer("POST /answers/run/acquirejob", func(r *http.Request) (int, any) {
		n := who(r)
		asked := read[struct{ JobMessageID string }](r)
		if n == nil || n.job == nil || strconv.FormatInt(n.job.ID, 10) != asked.JobMessageID || n.job.Status != "running" {
			return 404, map[string]any{"message": "no such job"}
		}
		inputs := []any{}
		for k, v := range n.job.Inputs {
			inputs = append(inputs, map[string]any{"k": k, "v": v})
		}
		about := []any{map[string]any{"k": "run_id", "v": strconv.FormatInt(n.job.run.id, 10)}, map[string]any{"k": "private", "v": map[string]any{"t": 3, "b": true}}}
		return 200, map[string]any{
			"jobId": asked.JobMessageID, "jobDisplayName": n.job.Name, "plan": map[string]any{"planId": "plan"},
			"contextData": map[string]any{"inputs": map[string]any{"t": 2, "d": inputs}, "github": map[string]any{"t": 2, "d": about}},
			"resources": map[string]any{"endpoints": []any{map[string]any{
				"name": "SystemVssConnection", "url": g.URL + "/answers/run/", "authorization": map[string]any{"parameters": map[string]any{"AccessToken": fmt.Sprint("job-", n.job.ID)}},
			}}},
		}
	})
	answer("POST /answers/run/completejob", func(r *http.Request) (int, any) {
		asked := read[struct {
			JobID, Conclusion string
			Outputs           map[string]struct{ Value string }
			Annotations       []struct{ Message string }
		}](r)
		for _, j := range g.jobs {
			if strconv.FormatInt(j.ID, 10) == asked.JobID && r.Header.Get("Authorization") == "Bearer job-"+asked.JobID && j.Status == "running" {
				j.Outputs = map[string]string{}
				for k, v := range asked.Outputs {
					j.Outputs[k] = v.Value
				}
				j.Note = asked.Annotations[0].Message
				g.complete(j, asked.Conclusion)
				return 200, nil
			}
		}
		return 404, map[string]any{"message": "no such job"}
	})
}

func (g *GitHub) runnerConfig(n *ghRunner, key *rsa.PrivateKey) string {
	pack := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.StdEncoding.EncodeToString(append([]byte("\xef\xbb\xbf"), b...))
	}
	text := func(n *big.Int) string { return base64.StdEncoding.EncodeToString(n.Bytes()) }
	return pack(map[string]string{
		".runner":      pack(map[string]any{"AgentId": n.id, "AgentName": n.name, "ServerUrlV2": g.URL + "/answers/broker/"}),
		".credentials": pack(map[string]any{"Data": map[string]any{"clientId": strconv.FormatInt(n.id, 10), "authorizationUrl": g.URL + "/answers/token"}}),
		".credentials_rsaparams": pack(map[string]any{
			"modulus": text(key.N), "exponent": text(big.NewInt(int64(key.E))), "d": text(key.D), "p": text(key.Primes[0]), "q": text(key.Primes[1]),
		}),
	})
}
