package oauth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Revoke revokes refreshToken at the issuer (RFC 7009), which ends its
// session. The error names the issuer and the status, never the token.
func (r Realm) Revoke(ctx context.Context, refreshToken string) error {
	form := url.Values{"client_id": {ClientID}, "token": {refreshToken}, "token_type_hint": {"refresh_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Contour.Issuer+revokePath, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("revoking the session: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := r.client().Do(req)
	if err != nil {
		return fmt.Errorf("revoking the session: cannot reach %s%s: %w", r.Contour.Issuer, r.vpnHint(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoking the session: %s answered HTTP %d", r.Contour.Issuer, resp.StatusCode)
	}
	return nil
}
