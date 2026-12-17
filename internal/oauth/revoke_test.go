package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestRevoke ends the session of the refresh token (L7).
func TestRevoke(t *testing.T) {
	iss := testutil.NewIssuer(t)
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	// The default client reaches the plain-HTTP fake.
	r := Realm{Contour: Contour{Name: "test", Issuer: iss.URL()}}.WithKey(testKey)
	if err := r.Revoke(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	if iss.Local.Alive(sid) || iss.Local.Revokes.Load() != 1 {
		t.Errorf("session alive %v, revokes %d", iss.Local.Alive(sid), iss.Local.Revokes.Load())
	}
	if _, err := r.Refresh(context.Background(), rt); err == nil {
		t.Error("the revoked session still refreshes")
	}
}

func TestRevoke_Errors(t *testing.T) {
	const secret = "refresh-secret-value"
	iss := testutil.NewIssuer(t)
	iss.Local.RevokeStatus.Store(http.StatusServiceUnavailable)
	err := testRealm(iss).Revoke(context.Background(), secret)
	if err == nil || !strings.Contains(err.Error(), iss.URL()+" answered HTTP 503") {
		t.Errorf("503: %v", err)
	}
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	err = Realm{Contour: Contour{Name: "dev", Issuer: down.URL}}.Revoke(context.Background(), secret)
	if err == nil || !strings.Contains(err.Error(), "cannot reach "+down.URL+" (dev needs the VPN)") {
		t.Errorf("unreachable: %v", err)
	}
	noSecrets(t, err.Error(), secret)
	err = Realm{Contour: Contour{Issuer: "http://bad\x7f"}}.Revoke(context.Background(), secret)
	if err == nil || !strings.HasPrefix(err.Error(), "revoking the session: ") {
		t.Errorf("bad issuer URL: %v", err)
	}
}
