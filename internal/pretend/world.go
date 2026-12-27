package pretend

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"golang.org/x/oauth2"
)

// World is a GitHub, a Google Cloud, an AWS and a Verda on one server.
type World struct {
	GitHub *GitHub
	Google *Google
	AWS    *AWS
	Verda  *Verda
	URL    string
	Client *http.Client
}

// NewWorld starts all of them. Trouble may be nil; it decides for each request of the controller whether it works.
func NewWorld(t testing.TB, trouble func(*http.Request) Trouble) *World {
	w := &World{GitHub: NewGitHub(), Google: NewGoogle(), AWS: NewAWS(), Verda: NewVerda()}
	if trouble == nil {
		trouble = func(*http.Request) Trouble { return None }
	}
	mux := http.NewServeMux()
	mux.Handle("/compute/", Unreliable(w.Google.Handler(), trouble))
	mux.Handle("/aws/", Unreliable(w.AWS.Handler(), trouble))
	mux.Handle("/verda/", Unreliable(w.Verda.Handler(), trouble))
	mux.Handle("/aws-metadata/", w.AWS.Metadata())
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

// Endpoint is where the services of the pretended AWS are.
func (w *World) Endpoint(service, region string) string {
	return w.URL + "/aws/" + service + "/" + region
}

// Keys are accepted by the pretended AWS.
func (w *World) Keys() aws.Config {
	return aws.Config{
		HTTPClient: w.Client,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "controller", SecretAccessKey: "pretended"}, nil
		}),
	}
}

// AppKey is a private key as GitHub gives it out for an App. It is made once for each test run.
var AppKey = sync.OnceValue(func() []byte {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
})
