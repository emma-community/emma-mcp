package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

func TestLookupContour(t *testing.T) {
	for _, tc := range []struct{ name, want, issuer, api, portal string }{
		{"", "prod", "https://auth.emma.ms/auth/realms/emma", "https://api.emma.ms/external", "https://portal.emma.ms"},
		{"prod", "prod", "https://auth.emma.ms/auth/realms/emma", "https://api.emma.ms/external", "https://portal.emma.ms"},
		{"dev", "dev", "https://auth.dev.emma.ms/auth/realms/emma", "https://api.dev.emma.ms/external", "https://portal.dev.emma.ms"},
		{"staging", "staging", "https://auth.staging.emma.ms/auth/realms/emma", "https://api.staging.emma.ms/external", "https://portal.staging.emma.ms"},
	} {
		c, err := LookupContour(tc.name)
		if err != nil || c != (Contour{Name: tc.want, Issuer: tc.issuer, APIURL: tc.api, PortalURL: tc.portal}) {
			t.Errorf("LookupContour(%q) = %+v, %v", tc.name, c, err)
		}
	}
	_, err := LookupContour("qa")
	if errclass.Of(err) != errclass.Usage || !strings.Contains(err.Error(), `unknown contour "qa"`) {
		t.Errorf("LookupContour(qa) = %v, want USAGE", err)
	}
}

// TestTokenError is AC8: how a refused, failed or unreadable token request
// is classified, without the token in the message.
func TestTokenError(t *testing.T) {
	const secret = "refresh-secret-value"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		class  int
		want   string
		grant  bool // wraps ErrInvalidGrant
	}{
		{"invalid_grant", 400, `{"error":"invalid_grant","error_description":"Session not active"}`, errclass.Auth, "invalid_grant: Session not active", true},
		{"invalid_dpop_proof", 400, `{"error":"invalid_dpop_proof","error_description":"DPoP proof is not active"}`, errclass.Auth, "refused the DPoP proof: invalid_dpop_proof: DPoP proof is not active (check the system clock", false},
		{"invalid_client", 401, `{"error":"invalid_client"}`, errclass.Auth, "client emma-mcp-local is not available on ", false},
		{"unauthorized_client", 400, `{"error":"unauthorized_client"}`, errclass.Auth, "client emma-mcp-local is not available on ", false},
		{"other code", 400, `{"error":"invalid_scope","error_description":"no offline"}`, errclass.Auth, "refused the token request: invalid_scope: no offline", false},
		{"no code", 403, `<html>forbidden</html>`, errclass.Auth, "refused the token request: HTTP 403", false},
		{"5xx", 503, `{"error":"invalid_grant"}`, errclass.Unknown, "answered HTTP 503", false},
		{"408 no code", 408, `<html>timeout</html>`, errclass.Unknown, "answered HTTP 408", false},
		{"425 no code", 425, ``, errclass.Unknown, "answered HTTP 425", false},
		{"429 no code", 429, `<html>slow down</html>`, errclass.Unknown, "answered HTTP 429", false},
		{"429 with a code", 429, `{"error":"invalid_request","error_description":"x"}`, errclass.Auth, "refused the token request: invalid_request: x", false},
		{"unreadable 200", 200, `{"token_type":"Bearer"}`, errclass.Unknown, "Post ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			r := Realm{Contour: Contour{Name: "test", Issuer: srv.URL}, HTTP: srv.Client()}
			_, err := r.Refresh(context.Background(), secret)
			if err == nil {
				t.Fatal("Refresh succeeded")
			}
			if got := errclass.Of(err); got != tc.class {
				t.Errorf("class %d, want %d: %v", got, tc.class, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q, want %q", err, tc.want)
			}
			if errors.Is(err, ErrInvalidGrant) != tc.grant {
				t.Errorf("errors.Is(ErrInvalidGrant) = %v", !tc.grant)
			}
			noSecrets(t, err.Error(), secret)
		})
	}
}

// TestTokenError_Unreachable: no answer is UNKNOWN; dev adds the VPN hint.
func TestTokenError_Unreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	for _, tc := range []struct{ contour, hint string }{{"prod", ""}, {"dev", " (dev needs the VPN)"}} {
		r := Realm{Contour: Contour{Name: tc.contour, Issuer: srv.URL}}
		_, err := r.Refresh(context.Background(), "rt")
		var ue *url.Error
		if errclass.Of(err) != errclass.Unknown || !errors.As(err, &ue) {
			t.Errorf("%s: %v, want UNKNOWN *url.Error", tc.contour, err)
		}
		if want := "cannot reach " + srv.URL + tc.hint + ":"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tc.contour, err, want)
		}
	}
}

// TestRefresh_Rotates: a refresh keeps the session's sid and rotates the
// refresh token (the fake answers as Keycloak 26).
func TestRefresh_Rotates(t *testing.T) {
	iss := testutil.NewIssuer(t)
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	got, err := testRealm(iss).Refresh(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	if got.SID != sid || got.Refresh == rt || got.RefreshTyp != "Offline" || got.Access == "" || got.Expiry.IsZero() {
		t.Errorf("Refresh = %v", got)
	}
	if err := got.Usable(); err != nil {
		t.Errorf("Usable: %v", err)
	}
}

// TestSameAPIURL: a trailing slash and the case of the scheme and host do
// not make another API; the path's case does.
func TestSameAPIURL(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"https://api.emma.ms/external/", "https://api.emma.ms/external", true},
		{"HTTPS://API.emma.ms/external", "https://api.emma.ms/external", true},
		{"https://api.emma.ms/External", "https://api.emma.ms/external", false},
		{"https://api.dev.emma.ms/external", "https://api.emma.ms/external", false},
		{"http://[::1", "http://[::1", true},
		{"http://[::1", "https://api.emma.ms/external", false},
	} {
		if got := SameAPIURL(tc.a, tc.b); got != tc.same {
			t.Errorf("SameAPIURL(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

// TestContourOfAPIURL: the API URL of each standard contour, in any
// spelling, names it; any other is custom.
func TestContourOfAPIURL(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"https://api.emma.ms/external", "prod"},
		{"https://api.staging.emma.ms/external/", "staging"},
		{"HTTPS://api.dev.emma.ms/external", "dev"},
		{"https://example.test/api", ""},
	} {
		c, ok := ContourOfAPIURL(tc.url)
		if c.Name != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", tc.url, c.Name, ok, tc.want)
		}
	}
}
