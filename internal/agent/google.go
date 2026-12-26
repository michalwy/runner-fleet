package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/google"
)

// GoogleMetadata is where every VM at Google finds its metadata server.
const GoogleMetadata = "http://metadata.google.internal"

// waitTime is how long one question waits for a change.
const waitTime = 5 * time.Minute

// Google is the Mailbox of a VM at Google: the metadata for orders, a guest attribute for the report.
type Google struct {
	base string
	http *http.Client
	etag string
}

// NewGoogle returns the mailbox. The base is GoogleMetadata, except in tests.
func NewGoogle(base string, client *http.Client) *Google {
	return &Google{base: base + "/computeMetadata/v1/instance/", http: client}
}

func (g *Google) call(ctx context.Context, method, path string, body []byte) (value []byte, etag string, err error) {
	ctx, cancel := context.WithTimeout(ctx, waitTime+30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, g.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	value, err = io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("metadata server: status %d for %s", resp.StatusCode, path)
	}
	return value, resp.Header.Get("ETag"), err
}

// next returns a value as soon as its tag is not the given one.
func (g *Google) next(ctx context.Context, path, etag string) (value []byte, newTag string, err error) {
	if etag == "" {
		return g.call(ctx, http.MethodGet, path, nil)
	}
	query := fmt.Sprintf("?wait_for_change=true&timeout_sec=%d&last_etag=%s", int(waitTime.Seconds()), etag)
	return g.call(ctx, http.MethodGet, path+query, nil)
}

// Orders waits for a change of the orders.
func (g *Google) Orders(ctx context.Context) (cloud.Orders, error) {
	var o cloud.Orders
	b, etag, err := g.next(ctx, "attributes/"+google.OrdersKey, g.etag)
	if err != nil {
		return o, err
	}
	g.etag = etag
	return o, json.Unmarshal(b, &o)
}

// Report replaces the guest attribute.
func (g *Google) Report(ctx context.Context, r cloud.Report) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, _, err = g.call(ctx, http.MethodPut, "guest-attributes/"+google.ReportPath, b)
	return err
}

// Preempted waits for the notice. An ordinary VM never gets one. Google does not say when the end comes, only that it is up to 30 seconds later.
func (g *Google) Preempted(ctx context.Context) (time.Time, error) {
	for etag := ""; ; {
		b, next, err := g.next(ctx, "preempted", etag)
		if err != nil {
			return time.Time{}, err
		}
		if strings.TrimSpace(string(b)) == "TRUE" {
			return time.Now().Add(goodbye), nil
		}
		if next == "" {
			return time.Time{}, errors.New("metadata server: no ETag")
		}
		etag = next
	}
}
