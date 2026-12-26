package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/aws"
)

const (
	// ordersEvery is how often a VM at AWS asks for new orders: S3 cannot wait for a change.
	ordersEvery = 2 * time.Second
	// noticeEvery is what AWS recommends for the notice of a Spot VM.
	noticeEvery = 5 * time.Second
)

// AWS is the Mailbox of a VM at AWS: two objects in S3. The keys for them come from the metadata service.
type AWS struct {
	metadata *imds.Client
	http     sdk.HTTPClient
	endpoint aws.Endpoint

	place    aws.Mailbox
	instance string
	s3       *s3.Client
	etag     *string // of the last orders
}

// NewAWS returns the mailbox. The endpoint is nil except in tests.
func NewAWS(client *http.Client, at aws.Endpoint) *AWS {
	return &AWS{
		metadata: imds.New(imds.Options{HTTPClient: client, EnableFallback: sdk.FalseTernary}),
		http:     client, endpoint: at,
	}
}

func (a *AWS) get(ctx context.Context, path string) (string, error) {
	reply, err := a.metadata.GetMetadata(ctx, &imds.GetMetadataInput{Path: path})
	if err != nil {
		return "", err
	}
	defer reply.Content.Close()
	b, err := io.ReadAll(reply.Content)
	return string(b), err
}

// Open finds out where the mailbox is. It has to work once before anything else.
func (a *AWS) Open(ctx context.Context) error {
	text, err := a.get(ctx, "tags/instance/"+aws.TagMailbox)
	if err != nil {
		return err
	}
	if a.place, err = aws.ParseMailbox(text); err != nil {
		return err
	}
	if a.instance, err = a.get(ctx, "instance-id"); err != nil {
		return err
	}
	keys := ec2rolecreds.New(func(o *ec2rolecreds.Options) { o.Client = a.metadata })
	a.s3 = aws.Bucket(sdk.Config{HTTPClient: a.http, Credentials: sdk.NewCredentialsCache(keys)}, a.place.Region, a.endpoint)
	return nil
}

func (a *AWS) key(object string) *string { return new(a.place.Key(a.instance, object)) }

// Orders waits for a change of the orders.
func (a *AWS) Orders(ctx context.Context) (o cloud.Orders, err error) {
	for {
		reply, err := a.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: &a.place.Bucket, Key: a.key(aws.OrdersKey), IfNoneMatch: a.etag})
		switch {
		case err == nil:
			defer reply.Body.Close()
			if err := json.NewDecoder(reply.Body).Decode(&o); err != nil {
				return o, err
			}
			a.etag = reply.ETag
			return o, nil
		case !aws.NotModified(err):
			return o, err
		}
		if !sleep(ctx, ordersEvery) {
			return o, ctx.Err()
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Report replaces the other object.
func (a *AWS) Report(ctx context.Context, r cloud.Report) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = a.s3.PutObject(ctx, &s3.PutObjectInput{Bucket: &a.place.Bucket, Key: a.key(aws.ReportKey), Body: bytes.NewReader(b)})
	return err
}

// Preempted asks for the notice, which is not there until there is one.
func (a *AWS) Preempted(ctx context.Context) (time.Time, error) {
	for {
		text, err := a.get(ctx, "spot/instance-action")
		var e interface{ HTTPStatusCode() int }
		switch {
		case err == nil:
			var notice struct {
				Time time.Time `json:"time"`
			}
			if err := json.Unmarshal([]byte(text), &notice); err != nil {
				return time.Time{}, fmt.Errorf("notice of the end: %w", err)
			}
			return notice.Time, nil
		case !errors.As(err, &e) || e.HTTPStatusCode() != http.StatusNotFound:
			return time.Time{}, err
		}
		if !sleep(ctx, noticeEvery) {
			return time.Time{}, ctx.Err()
		}
	}
}
