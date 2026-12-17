package auth

import (
	"errors"
	"testing"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
)

// TestServiceApp_NoCredentials: a service app with no credentials first
// names what works in service-app mode (both variables, the emma CLI
// login), then how to act as yourself instead.
func TestServiceApp_NoCredentials(t *testing.T) {
	_, err := NewServiceApp(config.Settings{}, nil).Client(t.Context())
	var ae *errclass.AuthError
	want := "no credentials: set both EMMA_CLIENT_ID and EMMA_CLIENT_SECRET in the server's environment or log in with " +
		"the emma CLI (`emma auth login`); to act as yourself instead, remove them (and --context / EMMA_CONTEXT) and run `emma-mcp login`"
	if !errors.As(err, &ae) || err.Error() != want {
		t.Errorf("got %v, want AuthError %q", err, want)
	}
}
