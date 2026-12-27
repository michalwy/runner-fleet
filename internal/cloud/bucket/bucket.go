// Package bucket keeps the mailboxes of VMs and what happened to them as objects in S3, or in a store that speaks its protocol. It is for clouds
// that have no such place of their own.
package bucket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// The things that can happen to a VM, as they are written down.
const (
	From    = "from"    // it exists
	Until   = "until"   // it is gone
	Taken   = "taken"   // the cloud took it back
	Deleted = "deleted" // somebody ordered its end
)

const (
	// kept is how far back the notes are used. Nothing earlier may be deleted.
	kept = 7 * 24 * time.Hour
	// stamp is a time in the name of an object.
	stamp = "20060102T150405Z"
)

// Bucket is the part of a bucket that belongs to one fleet.
type Bucket struct {
	S3    *s3.Client
	Name  string
	Fleet string // the names of all objects begin with it

	mu    sync.Mutex
	noted map[string]bool // notes that exist, so that they are not written again
}

// Client returns a client. The address is nil for AWS itself.
func Client(c sdk.Config, region string, at *string) *s3.Client {
	return s3.NewFromConfig(c, func(o *s3.Options) {
		o.Region, o.BaseEndpoint, o.UsePathStyle = region, at, at != nil
		o.RequestChecksumCalculation = sdk.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = sdk.ResponseChecksumValidationWhenRequired
	})
}

// missing tells whether the store answered that there is no such object. Asked only for its head, it cannot name the reason.
func missing(err error) bool {
	var e smithy.APIError
	return errors.As(err, &e) && (e.ErrorCode() == "NoSuchKey" || e.ErrorCode() == "NotFound")
}

// Write replaces an object.
func (b *Bucket) Write(ctx context.Context, key string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.put(ctx, key, body)
}

func (b *Bucket) put(ctx context.Context, key string, body []byte) error {
	_, err := b.S3.PutObject(ctx, &s3.PutObjectInput{Bucket: &b.Name, Key: &key, Body: bytes.NewReader(body)})
	return err
}

// Read reads an object, if there is one.
func (b *Bucket) Read(ctx context.Context, key string, v any) (found bool, err error) {
	reply, err := b.S3.GetObject(ctx, &s3.GetObjectInput{Bucket: &b.Name, Key: &key})
	if missing(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer reply.Body.Close()
	body, err := io.ReadAll(reply.Body)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(body, v)
}

// Exists tells whether there is such an object.
func (b *Bucket) Exists(ctx context.Context, key string) (bool, error) {
	_, err := b.S3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &b.Name, Key: &key})
	if missing(err) {
		return false, nil
	}
	return err == nil, err
}

// Remove deletes an object. No error if there is none.
func (b *Bucket) Remove(ctx context.Context, key string) error {
	_, err := b.S3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &b.Name, Key: &key})
	return err
}

// Prune deletes what was written before a time, below one directory of the fleet.
func (b *Bucket) Prune(ctx context.Context, directory string, before time.Time) error {
	pages := s3.NewListObjectsV2Paginator(b.S3, &s3.ListObjectsV2Input{Bucket: &b.Name, Prefix: new(b.Fleet + "/" + directory + "/")})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			if o.LastModified == nil || !o.LastModified.Before(before) {
				continue
			}
			if err := b.Remove(ctx, sdk.ToString(o.Key)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Bucket) lives() string { return b.Fleet + "/lives/" }

// Note writes down what happened to a VM. The time is in the name of an empty object, so one list tells everything.
func (b *Bucket) Note(ctx context.Context, vm, what string, at time.Time) error {
	return b.once(vm+"/"+what+"-"+at.UTC().Format(stamp), func(key string) error { return b.put(ctx, b.lives()+key, nil) })
}

// NoteOnce does so unless this program has noted the same for this VM already, at whatever time.
func (b *Bucket) NoteOnce(ctx context.Context, vm, what string, at time.Time) error {
	return b.once(vm+"/"+what, func(string) error { return b.Note(ctx, vm, what, at) })
}

func (b *Bucket) once(key string, do func(key string) error) error {
	b.mu.Lock()
	known := b.noted[key]
	b.mu.Unlock()
	if known {
		return nil
	}
	if err := do(key); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.noted == nil {
		b.noted = map[string]bool{}
	}
	b.noted[key] = true
	return nil
}

// Notes calls f for everything that was written down.
func (b *Bucket) Notes(ctx context.Context, f func(vm, what string, at time.Time)) error {
	pages := s3.NewListObjectsV2Paginator(b.S3, &s3.ListObjectsV2Input{Bucket: &b.Name, Prefix: new(b.lives())})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list the VMs of the past: %w", err)
		}
		for _, o := range page.Contents {
			vm, note, _ := strings.Cut(strings.TrimPrefix(sdk.ToString(o.Key), b.lives()), "/")
			what, text, _ := strings.Cut(note, "-")
			if at, err := time.Parse(stamp, text); err == nil {
				f(vm, what, at)
			}
		}
	}
	return nil
}

// Taken is part of cloud.Provider.
func (b *Bucket) Taken(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	taken := map[string]time.Time{}
	err := b.Notes(ctx, func(vm, what string, at time.Time) {
		if before, ok := taken[vm]; what == Taken && !at.Before(since) && (!ok || at.Before(before)) {
			taken[vm] = at // every controller that saw it has written its own time
		}
	})
	return taken, err
}

// Lives is part of cloud.Provider. A VM whose end nobody saw has none.
func (b *Bucket) Lives(ctx context.Context) (map[string]cloud.Life, time.Time, error) {
	since := time.Now().Add(-kept)
	lives := map[string]cloud.Life{}
	err := b.Notes(ctx, func(vm, what string, at time.Time) {
		life := lives[vm]
		switch {
		case what == From:
			life.From = at
		case what == Until && (life.Until.IsZero() || at.Before(life.Until)): // a later controller may have written a later one
			life.Until = at
		}
		lives[vm] = life
	})
	maps.DeleteFunc(lives, func(_ string, l cloud.Life) bool { return l.From.Before(since) })
	return lives, since, err
}

// Links let whoever has them use one mailbox until they end, and nothing else.
type Links struct {
	Orders string `json:"orders"` // to read
	Report string `json:"report"` // to write
}

// MostLife is how long a link can be valid.
const MostLife = 7 * 24 * time.Hour

// Reads returns a link with which everybody can read an object.
func (b *Bucket) Reads(ctx context.Context, key string, life time.Duration) (string, error) {
	r, err := s3.NewPresignClient(b.S3).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &b.Name, Key: &key}, s3.WithPresignExpires(life))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}

// Writes returns a link with which everybody can replace an object.
func (b *Bucket) Writes(ctx context.Context, key string, life time.Duration) (string, error) {
	r, err := s3.NewPresignClient(b.S3).PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &b.Name, Key: &key}, s3.WithPresignExpires(life))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}
