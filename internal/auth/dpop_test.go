package auth

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestUserTokens_DPoP is row 3: a refresh proves the stored key and saves
// the rotated refresh token with that key.
func TestUserTokens_DPoP(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	before, _ := st.get(iss.URL())
	if _, err := u.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := st.get(iss.URL())
	if after.Key != testKey || after.RefreshToken == before.RefreshToken || iss.Local.LastProofKey() != testKey.Thumbprint() ||
		iss.Local.BoundKey(after.RefreshToken) != testKey.Thumbprint() {
		t.Errorf("stored %v, last proof of the stored key %v", after, iss.Local.LastProofKey() == testKey.Thumbprint())
	}
}

// TestUserTokens_OtherKey is row 4: a refresh token kept with another key
// is refused as invalid_grant, which is "session expired"; the entry and
// the issuer's session are left as they are.
func TestUserTokens_OtherKey(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	s, _ := st.get(iss.URL())
	s.Key = oauth.NewKey()
	st.set(iss.URL(), s)
	_, err := u.Token(context.Background())
	if errclass.Of(err) != errclass.Auth || err == nil ||
		!strings.Contains(err.Error(), "session expired or revoked: run `emma-mcp login --contour test`") {
		t.Errorf("Token: %v", err)
	}
	if after, _ := st.get(iss.URL()); after != s || st.saves != 0 || !iss.Local.Alive(s.SID) {
		t.Errorf("stored %v (was %v), saves %d, session alive %v", after, s, st.saves, iss.Local.Alive(s.SID))
	}
}

// TestUserTokens_RefreshOnly: with an issuer that binds only the refresh
// token (a Bearer access token without cnf) the stored key refreshes and
// the rotated refresh token stays bound to it; another key is refused.
func TestUserTokens_RefreshOnly(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	iss.Local.Mode.Store(int32(testutil.RefreshOnly))
	before, _ := st.get(iss.URL())
	if _, err := u.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := st.get(iss.URL())
	if after.Key != testKey || after.RefreshToken == before.RefreshToken || iss.Local.BoundKey(after.RefreshToken) != testKey.Thumbprint() {
		t.Errorf("stored %v, rotated token bound to the stored key %v", after, iss.Local.BoundKey(after.RefreshToken) == testKey.Thumbprint())
	}

	iss, st, u, _ = signedIn(t)
	iss.Local.Mode.Store(int32(testutil.RefreshOnly))
	s, _ := st.get(iss.URL())
	s.Key = oauth.NewKey()
	st.set(iss.URL(), s)
	if _, err := u.Token(context.Background()); errclass.Of(err) != errclass.Auth || err == nil {
		t.Errorf("another key: %v", err)
	}
}

// TestSession_RedactedKey is row 10: no verb prints the key of a session.
func TestSession_RedactedKey(t *testing.T) {
	s := Session{RefreshToken: "refresh-secret", SID: "sid-1", Key: testKey}
	out := fmt.Sprintf("%v %+v %#v %s", s, s, s, s)
	if strings.Contains(out, testKey.Encode()) || strings.Contains(out, "refresh-secret") {
		t.Errorf("the output shows a secret: %d chars", len(out))
	}
}
