package config

import (
	"fmt"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// Settings are what the server talks to the API with, after the environment
// is laid over the selected context.
type Settings struct {
	// Context is the name of the selected context, or "" when none is.
	Context string
	// Contour is the context's contour; empty when APIURL decides.
	Contour string
	// APIURL is an explicit base URL; it wins over Contour.
	APIURL string
	// ClientID and ClientSecret are the service-app credentials.
	ClientID, ClientSecret string
	// ProjectGroup pins the project group; uuid.Nil leaves it to the SDK.
	ProjectGroup uuid.UUID
}

// ErrNoContext is returned (wrapped) by [Resolve] for a context that the
// config file does not hold.
var ErrNoContext = fmt.Errorf("no such context")

// Resolve selects the context called name, else the one $EMMA_CONTEXT names,
// else the current context, and lays the environment over it field by field:
// EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL and EMMA_PROJECT_GROUP_ID
// each win over the file. With no context selected, the environment alone
// decides.
func Resolve(cfg *Config, name string, getenv func(string) string) (Settings, error) {
	var s Settings
	if name == "" {
		name = getenv(EnvContext)
	}
	if name == "" {
		name = cfg.CurrentContext
	}
	if name != "" {
		ctx := cfg.Context(name)
		if ctx == nil {
			return s, fmt.Errorf("%w %q in the config file", ErrNoContext, name)
		}
		s.Context, s.Contour, s.APIURL = ctx.Name, ctx.Contour, ctx.APIURL
		s.ClientID, s.ClientSecret = ctx.ClientID, ctx.ClientSecret
		if ctx.ProjectGroup != "" {
			g, err := parseGroup(ctx.ProjectGroup)
			if err != nil {
				return s, fmt.Errorf("context %q: project-group: %w", name, err)
			}
			s.ProjectGroup = g
		}
	}
	if v := getenv(emma.EnvClientID); v != "" {
		s.ClientID = v
	}
	if v := getenv(emma.EnvClientSecret); v != "" {
		s.ClientSecret = v
	}
	if v := getenv(emma.EnvAPIURL); v != "" {
		s.APIURL = v
	}
	if v := getenv(emma.EnvProjectGroupID); v != "" {
		g, err := parseGroup(v)
		if err != nil {
			return s, fmt.Errorf("%s: %w", emma.EnvProjectGroupID, err)
		}
		s.ProjectGroup = g
	}
	return s, nil
}

func parseGroup(v string) (uuid.UUID, error) {
	g, err := uuid.Parse(v)
	if err != nil || g == uuid.Nil {
		return uuid.Nil, fmt.Errorf("%q is not a project group UUID", v)
	}
	return g, nil
}
