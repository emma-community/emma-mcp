// Package oauth is the local login of emma-mcp (stdio): the public client
// emma-mcp-local of the emma Keycloak realm of a contour, with PKCE in the
// browser, the refresh grant and token revocation. golang.org/x/oauth2 does
// the protocol; this package adds the loopback listener, the revocation and
// the reading of the claims it needs (typ and sid of the refresh token; uid,
// email and companyGlobalId of the access token), unverified: the tokens
// come straight from the issuer's token endpoint over TLS, and the API
// verifies the access token on every call.
package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// ClientID is the Keycloak client of the local login: public, PKCE S256,
// loopback redirect, offline_access.
const ClientID = "emma-mcp-local"

// Keycloak's fixed endpoint paths under the realm's issuer URL; no discovery
// fetch.
const (
	authPath   = "/protocol/openid-connect/auth"
	tokenPath  = "/protocol/openid-connect/token"
	revokePath = "/protocol/openid-connect/revoke"
)

// Contour is a standard emma contour: the issuer URL of its Keycloak realm,
// the base URL of its customer API and the base URL of its portal, whose
// sign-in page a login goes through. A test's fake issuer sets all three
// itself.
type Contour struct {
	Name      string
	Issuer    string
	APIURL    string
	PortalURL string
}

// LookupContour returns the contour called name: dev, staging or prod; ""
// is prod. Any other name is a USAGE error.
func LookupContour(name string) (Contour, error) {
	switch name {
	case "", "prod":
		return Contour{Name: "prod", Issuer: "https://auth.emma.ms/auth/realms/emma", APIURL: emma.DefaultBaseURL,
			PortalURL: "https://portal.emma.ms"}, nil
	case "dev", "staging":
		return Contour{Name: name, Issuer: "https://auth." + name + ".emma.ms/auth/realms/emma",
			APIURL: "https://api." + name + ".emma.ms/external", PortalURL: "https://portal." + name + ".emma.ms"}, nil
	}
	return Contour{}, errclass.Usagef("unknown contour %q (want dev, staging or prod)", name)
}

// standardContours are the names [LookupContour] knows.
var standardContours = []string{"prod", "staging", "dev"}

// ContourOfAPIURL is the standard contour whose customer API is at apiURL;
// false for a custom API URL.
func ContourOfAPIURL(apiURL string) (Contour, bool) {
	for _, name := range standardContours {
		c, _ := LookupContour(name)
		if SameAPIURL(apiURL, c.APIURL) {
			return c, true
		}
	}
	return Contour{}, false
}

// SameAPIURL reports whether a and b name the same API: the scheme and host
// in any case, the path without a trailing slash. A URL that does not
// parse is compared as it is written.
func SameAPIURL(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host) &&
		strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}

// Realm is the Keycloak realm of a contour as client emma-mcp-local uses it.
type Realm struct {
	Contour Contour
	// HTTP carries every request to the issuer; nil is a client whose
	// requests time out after 30 s.
	HTTP *http.Client
}

// requestTimeout bounds every request to the issuer when [Realm.HTTP] is
// nil: an issuer that takes the connection and never answers must not hang
// a login, a refresh or a logout. A variable for the tests.
var requestTimeout = 30 * time.Second

// client is the HTTP client of the requests to the issuer.
func (r Realm) client() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	return &http.Client{Timeout: requestTimeout}
}

// config is the OAuth configuration of the client; redirect is the
// loopback redirect URI of a login, "" for a refresh.
func (r Realm) config(redirect string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: ClientID,
		Endpoint: oauth2.Endpoint{AuthURL: r.Contour.Issuer + authPath, TokenURL: r.Contour.Issuer + tokenPath,
			AuthStyle: oauth2.AuthStyleInParams},
		RedirectURL: redirect,
		Scopes:      []string{"openid", "offline_access"},
	}
}

// context carries r's HTTP client to golang.org/x/oauth2.
func (r Realm) context(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, r.client())
}

// Refresh trades refreshToken for new tokens (refresh grant).
func (r Realm) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	t, err := r.config("").TokenSource(r.context(ctx), &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		return Tokens{}, r.tokenError(err)
	}
	return fromToken(t), nil
}

// ErrInvalidGrant is in the error of a token request the issuer refused
// with invalid_grant: the code or the refresh token is not (or no longer)
// valid.
var ErrInvalidGrant = errors.New("invalid_grant")

// tokenError classifies the error of a token request: no answer, a 5xx, a
// "try again later" (408, 425, 429) without an OAuth error code or an
// unreadable answer is a *url.Error (UNKNOWN: the next call tries again); a
// refusal is an [errclass.AuthError], wrapping [ErrInvalidGrant] for
// invalid_grant. No token or body is in the message.
func (r Realm) tokenError(err error) error {
	tokenURL := r.Contour.Issuer + tokenPath
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("cannot reach %s%s: %w", r.Contour.Issuer, r.vpnHint(), err)
		}
		return &url.Error{Op: "Post", URL: tokenURL, Err: err}
	}
	status := 0
	if re.Response != nil {
		status = re.Response.StatusCode
	}
	if status >= http.StatusInternalServerError || (re.ErrorCode == "" && tryLater(status)) {
		return &url.Error{Op: "Post", URL: tokenURL, Err: fmt.Errorf("%s answered HTTP %d", r.Contour.Issuer, status)}
	}
	switch re.ErrorCode {
	case "invalid_grant":
		return &errclass.AuthError{Err: fmt.Errorf("%w: %s", ErrInvalidGrant, re.ErrorDescription)}
	case "invalid_dpop_proof":
		// The proof carries its time (iat): a skewed clock is the usual cause.
		return &errclass.AuthError{Err: fmt.Errorf("%s refused the DPoP proof: %s: %s (check the system clock: the proof carries the time)", r.Contour.Issuer, re.ErrorCode, re.ErrorDescription)}
	case "invalid_client", "unauthorized_client":
		return &errclass.AuthError{Err: fmt.Errorf("client %s is not available on %s", ClientID, r.Contour.Issuer)}
	case "":
		return &errclass.AuthError{Err: fmt.Errorf("%s refused the token request: HTTP %d", r.Contour.Issuer, status)}
	}
	return &errclass.AuthError{Err: fmt.Errorf("%s refused the token request: %s: %s", r.Contour.Issuer, re.ErrorCode, re.ErrorDescription)}
}

// tryLater reports whether an HTTP status says "try again later" rather
// than "refused".
func tryLater(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests
}

// vpnHint is the hint of an unreachable issuer: dev is reachable only on
// the VPN.
func (r Realm) vpnHint() string {
	if r.Contour.Name == "dev" {
		return " (dev needs the VPN)"
	}
	return ""
}
