package choices

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// ConfigMap keeps the choices in a ConfigMap of Kubernetes, with one key for each profile and each changed setting. So the controller can move to another
// machine. It needs three calls of the API, which is no reason for Kubernetes' large client.
type ConfigMap struct {
	Name      string
	Namespace string
	URL       string // of the API
	Client    *http.Client
	Token     func() (string, error)
}

const account = "/var/run/secrets/kubernetes.io/serviceaccount/"

// InCluster returns a ConfigMap in the namespace of the pod in which the program runs.
func InCluster(name string) (*ConfigMap, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("choices.kubernetes: this is no pod in Kubernetes")
	}
	namespace, err := os.ReadFile(account + "namespace")
	if err != nil {
		return nil, fmt.Errorf("choices.kubernetes: the pod needs the token of its service account: %w", err)
	}
	ca, err := os.ReadFile(account + "ca.crt")
	if err != nil {
		return nil, fmt.Errorf("choices.kubernetes: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("choices.kubernetes: the certificate of the cluster is not readable")
	}
	return &ConfigMap{
		Name: name, Namespace: strings.TrimSpace(string(namespace)), URL: "https://" + net.JoinHostPort(host, port),
		Client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}},
		// Kubernetes replaces the token every hour or so.
		Token: func() (string, error) {
			b, err := os.ReadFile(account + "token")
			return strings.TrimSpace(string(b)), err
		},
	}, nil
}

// object is a ConfigMap as it came, so that what others wrote into it, such as labels, stays.
type object map[string]any

func (o object) revision() string {
	meta, _ := o["metadata"].(map[string]any)
	version, _ := meta["resourceVersion"].(string)
	return version
}

func (o object) data() map[string]string {
	texts := map[string]string{}
	data, _ := o["data"].(map[string]any)
	for key, value := range data {
		texts[key], _ = value.(string)
	}
	return texts
}

type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string { return fmt.Sprintf("status %d: %s", e.code, e.message) }

func is(err error, code int) bool {
	var e *statusError
	return errors.As(err, &e) && e.code == code
}

// Load is part of Store.
func (m *ConfigMap) Load(ctx context.Context) (Choices, error) {
	o, err := m.get(ctx)
	if err != nil {
		return Choices{}, err
	}
	return decode(o.data(), o.revision()), nil
}

// Save is part of Store.
func (m *ConfigMap) Save(ctx context.Context, c Choices) error {
	o, err := m.get(ctx)
	if err != nil {
		return err
	}
	if o.revision() != c.Revision {
		return ErrConflict
	}
	method, name := http.MethodPut, "/"+m.Name
	if o == nil {
		method, name = http.MethodPost, ""
		o = object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": m.Name}}
	}
	o["data"] = encode(c)
	switch err = m.call(ctx, method, name, o, nil); {
	case is(err, http.StatusConflict): // it carries the revision, so Kubernetes notices what happened since the get
		return ErrConflict
	case is(err, http.StatusForbidden) && method == http.MethodPost:
		return fmt.Errorf("ConfigMap %s does not exist, and the controller may not create it: %w", m.Name, err)
	case err != nil:
		return fmt.Errorf("ConfigMap %s: %w", m.Name, err)
	}
	return nil
}

// get returns nil if there is none.
func (m *ConfigMap) get(ctx context.Context) (object, error) {
	var o object
	err := m.call(ctx, http.MethodGet, "/"+m.Name, nil, &o)
	if is(err, http.StatusNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ConfigMap %s: %w", m.Name, err)
	}
	return o, nil
}

func (m *ConfigMap) call(ctx context.Context, method, name string, body, reply any) error {
	token, err := m.Token()
	if err != nil {
		return err
	}
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.URL+"/api/v1/namespaces/"+m.Namespace+"/configmaps"+name, content)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.Client.Do(req)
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
			e.Message = http.StatusText(resp.StatusCode)
		}
		return &statusError{resp.StatusCode, e.Message}
	}
	if reply == nil {
		return nil
	}
	return json.Unmarshal(b, reply)
}
