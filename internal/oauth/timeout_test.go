package oauth

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// TestRealm_NoAnswer is F4/F12: with no HTTP client of its own, a realm
// whose issuer takes the connection and never answers fails the code
// exchange, the refresh and the revocation after the request timeout
// instead of hanging.
func TestRealm_NoAnswer(t *testing.T) {
	if requestTimeout != 30*time.Second {
		t.Errorf("request timeout %s, want 30s", requestTimeout)
	}
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	old := requestTimeout
	requestTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestTimeout = old })

	r := Realm{Contour: Contour{Name: "test", Issuer: srv.URL, PortalURL: testPortal}}
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		call  func() error
		class int
	}{
		{"exchange", func() error {
			_, err := r.Login(ctx, LoginOptions{Out: &bytes.Buffer{}, Timeout: 10 * time.Second, Open: func(u string) error {
				redirect, state := callbackURL(t, u)
				go func() {
					req, _ := http.NewRequestWithContext(ctx, http.MethodGet, redirect+"?state="+state+"&code=c", nil)
					if resp, err := http.DefaultClient.Do(req); err == nil {
						_ = resp.Body.Close()
					}
				}()
				return nil
			}})
			return err
		}, errclass.Unknown},
		{"refresh", func() error { _, err := r.Refresh(ctx, "rt"); return err }, errclass.Unknown},
		{"revoke", func() error { return r.Revoke(ctx, "rt") }, errclass.Unknown},
	} {
		done := make(chan error, 1)
		go func() { done <- tc.call() }()
		select {
		case err := <-done:
			if errclass.Of(err) != tc.class {
				t.Errorf("%s: class %d: %v", tc.name, errclass.Of(err), err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no error after 5 s: the request has no timeout", tc.name)
		}
	}
}
