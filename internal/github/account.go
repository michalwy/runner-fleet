package github

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/actions/scaleset"
)

// Account is a person or an organization whose repositories are only read. Its token can do nothing else, whatever the App may do.
type Account struct{ rest *rest }

// OpenAccount asks GitHub nothing yet.
func OpenAccount(at Address, app App, owner string, client *http.Client) (*Account, error) {
	key, err := parseKey(app.Key)
	if err != nil {
		return nil, err
	}
	provider := &scaleset.SignerJWTProvider{ClientID: strconv.FormatInt(app.ID, 10), Signer: key}
	return &Account{&rest{base: at.API, owner: owner, http: client, app: provider}}, nil
}

// Repositories returns the names (owner/name) of those that the App can see and in which something can run, and how many calls that took.
func (a *Account) Repositories(ctx context.Context) (names []string, calls int, err error) {
	token, err := a.rest.installationToken(ctx)
	if err != nil {
		return nil, 0, err
	}
	for page := 1; ; page++ {
		var reply struct {
			Repositories []struct {
				Name     string `json:"full_name"`
				Archived bool   `json:"archived"`
				Disabled bool   `json:"disabled"`
			} `json:"repositories"`
		}
		calls++
		if err := a.rest.send(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", pageSize, page), token, nil, &reply); err != nil {
			return nil, calls, fmt.Errorf("repositories of %s: %w", a.rest.owner, err)
		}
		for _, r := range reply.Repositories {
			if !r.Archived && !r.Disabled {
				names = append(names, r.Name)
			}
		}
		if len(reply.Repositories) < pageSize {
			return names, calls, nil
		}
	}
}

// Left returns how many calls GitHub allows for the installation of the App until a time. GitHub does not count this question.
func (a *Account) Left(ctx context.Context) (calls int, until time.Time, err error) {
	token, err := a.rest.installationToken(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	var reply struct {
		Resources struct {
			Core struct {
				Remaining int   `json:"remaining"`
				Reset     int64 `json:"reset"`
			} `json:"core"`
		} `json:"resources"`
	}
	if err := a.rest.send(ctx, http.MethodGet, "/rate_limit", token, nil, &reply); err != nil {
		return 0, time.Time{}, fmt.Errorf("rate limit of %s: %w", a.rest.owner, err)
	}
	return reply.Resources.Core.Remaining, time.Unix(reply.Resources.Core.Reset, 0), nil
}

// Reader looks at one of its repositories (owner/name). It knows nothing yet.
func (a *Account) Reader(name string) *Reader { return newReader(a.rest, name) }
