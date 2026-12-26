package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud/google"
)

// Without a key: another identity, such as the service account of a Kubernetes pod, is exchanged for tokens of Google. The file with
// that identity is replaced now and then, so it must be read again for every new token.
func TestWorkloadIdentity(t *testing.T) {
	calls := 0
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
	// Both tokens are so short that every call needs new ones.
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{
			"access_token": "federated " + r.FormValue("subject_token"), "token_type": "Bearer", "expires_in": 1,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	})
	mux.HandleFunc("POST /impersonate", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"accessToken": "for " + r.Header.Get("Authorization"), "expireTime": time.Now().Add(time.Second).UTC().Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /compute/v1/projects/my-ci-project/aggregated/instances", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got, want := r.Header.Get("Authorization"), fmt.Sprintf("Bearer for Bearer federated pod-%d", calls); got != want {
			t.Errorf("call %d came with %q, want %q", calls, got, want)
		}
		reply(w, map[string]any{})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	dir := t.TempDir()
	identity, file := filepath.Join(dir, "token"), filepath.Join(dir, "google.json")
	b, err := json.Marshal(map[string]any{
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/ci/providers/cluster",
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          server.URL + "/token",
		"credential_source":  map[string]any{"file": identity},

		"service_account_impersonation_url": server.URL + "/impersonate",
	})
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, content []byte) {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(file, b)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)

	tokens, err := googleTokens(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g := google.New(google.Settings{Fleet: "example", Project: "my-ci-project"}, server.URL+"/compute/v1", server.Client(), tokens)
	for n := range 2 {
		write(identity, fmt.Appendf(nil, "pod-%d", n+1))
		if _, err := g.List(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Errorf("%d calls, want 2", calls)
	}
}
