// Package auth supplies the emma API client a tool call acts with.
//
// Both modes expose the same tools; only where the credentials come from
// differs. A [Source] hides that: `emma-mcp stdio` uses one
// service app for every call ([ServiceApp]); `emma-mcp serve` acts as the
// signed-in user of each request ([Users]), whose [Caller] and project the
// request's context carries.
package auth

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/buildinfo"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
)

// Source returns the SDK client a tool call talks to the API with. ctx is
// the call's context. Credentials never leave the Source: not in tool
// arguments, results or errors.
type Source interface {
	Client(ctx context.Context) (*emma.Client, error)
}

// ServiceApp is the [Source] of one service app: the client id and secret of
// the resolved CLI context and environment. Its client is built on first use
// and shared by every call; the SDK issues the token and refreshes it before
// it expires.
type ServiceApp struct {
	settings config.Settings
	http     *http.Client

	once   sync.Once
	client *emma.Client
	err    error
}

// NewServiceApp returns the [Source] of the service app in s. hc, when not
// nil, carries every request (tests point it at a fake gateway); nil keeps the
// SDK's own client and timeouts.
func NewServiceApp(s config.Settings, hc *http.Client) *ServiceApp {
	return &ServiceApp{settings: s, http: hc}
}

// Client returns the service app's client. Without a client id and secret it
// fails with an [errclass.AuthError] that says how to log in.
func (a *ServiceApp) Client(ctx context.Context) (*emma.Client, error) {
	a.once.Do(func() { a.client, a.err = a.newClient(ctx) })
	return a.client, a.err
}

// apiOptions are the SDK options of where the API is and how to reach it:
// the User-Agent, the base URL (or contour) of s, and hc when not nil.
func apiOptions(s config.Settings, hc *http.Client) []emma.Option {
	opts := []emma.Option{emma.WithUserAgent(buildinfo.UserAgent())}
	switch {
	case s.APIURL != "":
		opts = append(opts, emma.WithBaseURL(s.APIURL))
	case s.Contour != "":
		opts = append(opts, emma.WithContour(s.Contour))
	}
	if hc != nil {
		opts = append(opts, emma.WithHTTPClient(hc))
	}
	return opts
}

// newClient builds an SDK client from the settings, copied from emma-cli-v3
// (internal/cli newClient). Every setting is passed as an explicit option, so
// the SDK's own reading of the environment never overrides what was resolved.
func (a *ServiceApp) newClient(ctx context.Context) (*emma.Client, error) {
	s := a.settings
	if s.ClientID == "" || s.ClientSecret == "" {
		return nil, &errclass.AuthError{Err: fmt.Errorf(
			"no credentials: set both %s and %s in the server's environment or log in with the emma CLI (`emma auth login`); "+
				"to act as yourself instead, remove them (and --context / %s) and run `emma-mcp login`",
			emma.EnvClientID, emma.EnvClientSecret, config.EnvContext)}
	}
	opts := append([]emma.Option{emma.WithCredentials(s.ClientID, s.ClientSecret)}, apiOptions(s, a.http)...)
	if s.ProjectGroup != uuid.Nil {
		opts = append(opts, emma.WithProjectGroup(s.ProjectGroup))
	}
	c, err := emma.New(ctx, opts...)
	if err != nil {
		return nil, errclass.Usagef("%v", err)
	}
	return c, nil
}
