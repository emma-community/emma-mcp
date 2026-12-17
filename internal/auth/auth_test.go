package auth

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

func TestServiceApp_Client(t *testing.T) {
	g := testutil.NewGateway(t)
	pinned := uuid.New()
	src := NewServiceApp(config.Settings{
		APIURL: g.BaseURL(), ClientID: testutil.ClientID, ClientSecret: testutil.ClientSecret, ProjectGroup: pinned,
	}, g.Client())
	c, err := src.Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := src.Client(t.Context()); c2 != c {
		t.Error("a second call built a second client")
	}
	if c.BaseURL() != g.BaseURL() {
		t.Errorf("base URL %s", c.BaseURL())
	}
	s, err := c.Scope(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The pinned group wins over the lookup.
	if s.ProjectGroupID != pinned || s.ProjectID != g.Project {
		t.Errorf("scope %+v", s)
	}
}

func TestServiceApp_Contour(t *testing.T) {
	c, err := NewServiceApp(config.Settings{Contour: "dev", ClientID: "a", ClientSecret: "b"}, nil).Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL() != "https://api.dev.emma.ms/external" {
		t.Errorf("base URL %s", c.BaseURL())
	}
	// An explicit URL wins over the contour.
	c, err = NewServiceApp(config.Settings{Contour: "dev", APIURL: "https://gw.example/external", ClientID: "a", ClientSecret: "b"}, nil).Client(t.Context())
	if err != nil || c.BaseURL() != "https://gw.example/external" {
		t.Errorf("base URL %v %v", c, err)
	}
}

func TestServiceApp_Errors(t *testing.T) {
	_, err := NewServiceApp(config.Settings{ClientID: "a"}, nil).Client(t.Context())
	if errclass.Of(err) != errclass.Auth || !errors.As(err, new(*errclass.AuthError)) {
		t.Errorf("no secret: %v", err)
	}
	_, err = NewServiceApp(config.Settings{Contour: "qa", ClientID: "a", ClientSecret: "b"}, nil).Client(t.Context())
	if errclass.Of(err) != errclass.Usage {
		t.Errorf("unknown contour: %v (class %d)", err, errclass.Of(err))
	}
}
