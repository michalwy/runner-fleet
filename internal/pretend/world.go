package pretend

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"golang.org/x/oauth2"
)

// World is a GitHub and a Google Cloud on one server.
type World struct {
	GitHub *GitHub
	Google *Google
	URL    string
	Client *http.Client
}

// NewWorld starts both. Trouble may be nil; it decides for each request of the controller whether it works.
func NewWorld(t testing.TB, trouble func(*http.Request) Trouble) *World {
	w := &World{GitHub: NewGitHub(), Google: NewGoogle()}
	if trouble == nil {
		trouble = func(*http.Request) Trouble { return None }
	}
	mux := http.NewServeMux()
	mux.Handle("/compute/", Unreliable(w.Google.Handler(), trouble))
	mux.Handle("/metadata/", w.Google.Handler())
	mux.Handle("/", Unreliable(w.GitHub.Handler(), trouble))
	server := httptest.NewTestServer(t, mux)
	w.Client = server.Client()
	w.URL, w.GitHub.URL = server.URL, server.URL
	return w
}

// Tokens are accepted by the pretended Google.
func (w *World) Tokens() oauth2.TokenSource {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "google"})
}

// AppKey is a private key as GitHub gives it out for an App. It is made once for each test run.
var AppKey = sync.OnceValue(func() []byte {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
})
