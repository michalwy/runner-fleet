package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/bucket"
)

// LinksFile is where the start script leaves the links of a VM whose cloud has no mailbox and no identity for it. Only root can read it, so the
// jobs cannot.
const LinksFile = "/etc/runner-fleet/mailbox.json"

// Links is a Mailbox of two links to objects, one to read and one to write. Whoever has a link can use it, so it must not get into the log.
type Links struct {
	links bucket.Links
	http  *http.Client
	etag  string // of the last orders
	last  []byte
}

// NewLinks reads the content of LinksFile.
func NewLinks(file []byte, client *http.Client) (*Links, error) {
	l := &Links{http: client}
	if err := json.Unmarshal(file, &l.links); err != nil {
		return nil, fmt.Errorf("%s: %w", LinksFile, err)
	}
	if l.links.Orders == "" || l.links.Report == "" {
		return nil, errors.New(LinksFile + ": a link is missing")
	}
	return l, nil
}

func (l *Links) call(ctx context.Context, method, link string, body []byte) (answer []byte, etag string, err error) {
	req, err := http.NewRequestWithContext(ctx, method, link, bytes.NewReader(body))
	if err != nil {
		return nil, "", errors.New("mailbox: the link is broken")
	}
	if method == http.MethodGet && l.etag != "" {
		req.Header.Set("If-None-Match", l.etag)
	}
	reply, err := l.http.Do(req)
	if e, ok := errors.AsType[*url.Error](err); ok {
		err = e.Err // without the link
	}
	if err != nil {
		return nil, "", fmt.Errorf("mailbox: %w", err)
	}
	defer reply.Body.Close()
	b, err := io.ReadAll(reply.Body)
	if err != nil {
		return nil, "", fmt.Errorf("mailbox: %w", err)
	}
	if reply.StatusCode != http.StatusOK && reply.StatusCode != http.StatusNotModified {
		return nil, "", fmt.Errorf("mailbox: %s", reply.Status)
	}
	if reply.StatusCode == http.StatusNotModified {
		return l.last, l.etag, nil
	}
	return b, reply.Header.Get("ETag"), nil
}

// Orders waits for a change of the orders. A store that ignores If-None-Match only costs more traffic.
func (l *Links) Orders(ctx context.Context) (o cloud.Orders, err error) {
	for {
		b, etag, err := l.call(ctx, http.MethodGet, l.links.Orders, nil)
		if err != nil {
			return o, err
		}
		if !bytes.Equal(b, l.last) {
			if err := json.Unmarshal(b, &o); err != nil {
				return o, fmt.Errorf("orders: %w", err)
			}
			l.etag, l.last = etag, b
			return o, nil
		}
		if !sleep(ctx, ordersEvery) {
			return o, ctx.Err()
		}
	}
}

// Report replaces the other object.
func (l *Links) Report(ctx context.Context, r cloud.Report) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, _, err = l.call(ctx, http.MethodPut, l.links.Report, b)
	return err
}

// Preempted waits for ever: a cloud with such a mailbox takes a VM back without a word.
func (l *Links) Preempted(ctx context.Context) (time.Time, error) {
	<-ctx.Done()
	return time.Time{}, ctx.Err()
}
