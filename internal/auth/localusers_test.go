package auth

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// local is a signed-in user on a fake issuer and gateway.
type local struct {
	iss   *testutil.Issuer
	g     *testutil.Gateway
	store *memStore
	dir   *LocalUsers
}

func newLocal(t *testing.T, s config.Settings) *local {
	t.Helper()
	iss := testutil.NewIssuer(t)
	g := testutil.NewGateway(t)
	iss.Company = g.Company
	g.Accept = iss.Local.Issued
	st := newMemStore()
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	st.set(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
	realm := oauth.Realm{Contour: oauth.Contour{Name: "test", Issuer: iss.URL(), APIURL: g.BaseURL()}, HTTP: iss.Client()}
	return &local{iss: iss, g: g, store: st, dir: NewLocalUsers(NewUserTokens(realm, st, &strings.Builder{}), s, g.Client())}
}

// projects makes the gateway answer the project list with ids, slowly
// enough for concurrent first calls to overlap; status, when not 200, is
// the answer instead.
func (l *local) projects(status int, ids ...uuid.UUID) {
	l.g.On(http.MethodGet, "/external/v1/projects", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"code":"REFUSED","message":"no"}`))
			return
		}
		var rows []string
		for i, id := range ids {
			rows = append(rows, `{"id":`+string(rune('1'+i))+`,"name":"p","globalId":"`+id.String()+`","projectGroupId":"`+l.g.Group.String()+`"}`)
		}
		_, _ = w.Write([]byte(`{"last":true,"content":[` + strings.Join(rows, ",") + `]}`))
	})
}

func (l *local) scoped(project uuid.UUID) error {
	_, err := l.dir.Client(WithProject(context.Background(), project.String()))
	return err
}

// TestLocalUsers_Scope: a scoped call finds the project's group in the
// user's project list, read once and kept (L5, AC13).
func TestLocalUsers_Scope(t *testing.T) {
	l := newLocal(t, config.Settings{})
	ctx := context.Background()
	c, err := l.dir.Client(WithProject(ctx, l.g.Project.String()))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := c.Scope(ctx)
	if s.CompanyID != l.g.Company || s.ProjectGroupID != l.g.Group || s.ProjectID != l.g.Project {
		t.Errorf("scope %+v", s)
	}
	if err := l.scoped(l.g.Project); err != nil || l.g.ProjectReads.Load() != 1 {
		t.Errorf("second call: %v, reads %d", err, l.g.ProjectReads.Load())
	}
	// No project: a client with no scope, and no read.
	c, err = l.dir.Client(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Scope(ctx); err == nil || l.g.ProjectReads.Load() != 1 {
		t.Errorf("unscoped client: scope err %v, reads %d", err, l.g.ProjectReads.Load())
	}
	// A project id that is not a UUID is USAGE, before any read.
	if _, err := l.dir.Client(WithProject(ctx, "app")); toolerr.Of(err).Code != toolerr.CodeUsage {
		t.Errorf("not a UUID: %v", err)
	}
}

// TestLocalUsers_FirstCallsShareRead is AC13: concurrent first scoped
// calls read the list once.
func TestLocalUsers_FirstCallsShareRead(t *testing.T) {
	l := newLocal(t, config.Settings{})
	l.projects(http.StatusOK, l.g.Project)
	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := range errs {
		wg.Go(func() { errs[i] = l.scoped(l.g.Project) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if n := l.g.ProjectReads.Load(); n != 1 {
		t.Errorf("reads %d, want 1", n)
	}
}

// TestLocalUsers_UnknownProject: a project not in the kept list is
// NOT_FOUND with the hint, without reading the list again; an empty list
// is kept too. emma_projects_list (Projects) reads it again, and a new
// project is then found (L5, C6).
func TestLocalUsers_UnknownProject(t *testing.T) {
	l := newLocal(t, config.Settings{})
	l.projects(http.StatusOK)
	fresh := uuid.New()
	for range 2 {
		e := toolerr.Of(l.scoped(fresh))
		if e.Code != toolerr.CodeNotFound || e.Hint != "call emma_projects_list and pass one of its ids as project" {
			t.Errorf("unknown project: %+v", e)
		}
	}
	if n := l.g.ProjectReads.Load(); n != 1 {
		t.Errorf("reads %d, want 1", n)
	}
	l.projects(http.StatusOK, fresh)
	ps, err := l.dir.Projects(context.Background())
	if err != nil || len(ps) != 1 || l.g.ProjectReads.Load() != 2 {
		t.Fatalf("Projects = %d, %v, reads %d", len(ps), err, l.g.ProjectReads.Load())
	}
	if err := l.scoped(fresh); err != nil || l.g.ProjectReads.Load() != 2 {
		t.Errorf("new project: %v, reads %d", err, l.g.ProjectReads.Load())
	}
}

// TestLocalUsers_ReadErrorNotKept: a failed read is not kept; the next
// call reads again (L5, C7).
func TestLocalUsers_ReadErrorNotKept(t *testing.T) {
	for _, tc := range []struct {
		status int
		class  int
	}{{http.StatusServiceUnavailable, errclass.Unknown}, {http.StatusForbidden, errclass.Auth}} {
		l := newLocal(t, config.Settings{})
		l.projects(tc.status)
		if err := l.scoped(l.g.Project); errclass.Of(err) != tc.class {
			t.Errorf("%d: %v, want class %d", tc.status, err, tc.class)
		}
		l.projects(http.StatusOK, l.g.Project)
		if err := l.scoped(l.g.Project); err != nil {
			t.Errorf("after %d: %v", tc.status, err)
		}
		if n := l.g.ProjectReads.Load(); n < 2 {
			t.Errorf("after %d: reads %d", tc.status, n)
		}
	}
}

// TestLocalUsers_OtherUser: the kept list is the signed-in user's; after
// another user signs in, it is read again for them (L5, C8).
func TestLocalUsers_OtherUser(t *testing.T) {
	l := newLocal(t, config.Settings{})
	if err := l.scoped(l.g.Project); err != nil {
		t.Fatal(err)
	}
	l.iss.Local.SetUser("9999")
	rt, sid := l.iss.Local.NewSession(testKey.Thumbprint())
	l.store.set(l.iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
	tok, _ := l.dir.tokens.Token(context.Background())
	l.dir.tokens.Invalidate(tok)
	if err := l.scoped(l.g.Project); err != nil || l.g.ProjectReads.Load() != 2 {
		t.Errorf("other user: %v, reads %d", err, l.g.ProjectReads.Load())
	}
	who, _ := l.dir.User(context.Background())
	if who.UserID != "9999" {
		t.Errorf("user %+v", who)
	}
}

// TestLocalUsers_Pages: CachedProjects serves the kept list (a cursor
// page of emma_projects_list), reading it only when none is kept;
// Projects always reads.
func TestLocalUsers_Pages(t *testing.T) {
	l := newLocal(t, config.Settings{})
	ctx := context.Background()
	if ps, err := l.dir.CachedProjects(ctx); err != nil || len(ps) != 2 || l.g.ProjectReads.Load() != 1 {
		t.Fatalf("first CachedProjects: %d, %v, reads %d", len(ps), err, l.g.ProjectReads.Load())
	}
	if _, err := l.dir.CachedProjects(ctx); err != nil || l.g.ProjectReads.Load() != 1 {
		t.Errorf("cached: %v, reads %d", err, l.g.ProjectReads.Load())
	}
	if _, err := l.dir.Projects(ctx); err != nil || l.g.ProjectReads.Load() != 2 {
		t.Errorf("Projects: %v, reads %d", err, l.g.ProjectReads.Load())
	}
}

// TestLocalUsers_User: who the user is, from the access token, with no
// MCP scopes (C14).
func TestLocalUsers_User(t *testing.T) {
	l := newLocal(t, config.Settings{})
	who, err := l.dir.User(context.Background())
	if err != nil || who.CompanyID != l.g.Company.String() || who.UserID != testutil.UserUID || who.Email != testutil.UserEmail || who.Scopes != nil {
		t.Errorf("User = %+v, %v", who, err)
	}
}

// TestLocalUsers_NoCompanyClaim: a token without companyGlobalId names the
// local client (C14).
func TestLocalUsers_NoCompanyClaim(t *testing.T) {
	l := newLocal(t, config.Settings{})
	l.iss.Local.Shape(testutil.TokenShape{Omit: "companyGlobalId"})
	err := l.scoped(l.g.Project)
	if errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "the emma-mcp-local client lacks its claim mapper") {
		t.Errorf("Client: %v", err)
	}
}

// TestLocalUsers_Replay401 is AC9: a token the gateway refuses once is
// renewed and the call replayed; one it always refuses is AUTH.
func TestLocalUsers_Replay401(t *testing.T) {
	l := newLocal(t, config.Settings{})
	first, _ := l.dir.tokens.Token(context.Background())
	l.g.Accept = func(tok string) bool { return tok != first && l.iss.Local.Issued(tok) }
	if _, err := l.dir.Projects(context.Background()); err != nil {
		t.Errorf("replay: %v", err)
	}
	if n := l.iss.Local.Refreshes.Load(); n != 2 {
		t.Errorf("refreshes %d, want 2", n)
	}
	l.g.Accept = func(string) bool { return false }
	before := len(l.g.Bearers())
	if _, err := l.dir.Projects(context.Background()); errclass.Of(err) != errclass.Auth {
		t.Errorf("permanent 401: %v", err)
	}
	if n := len(l.g.Bearers()) - before; n != 2 {
		t.Errorf("permanent 401: %d requests, want 2 (one replay, no loop)", n)
	}
}

// TestLocalUsers_BadContourURL: a contour whose API URL the SDK refuses is
// USAGE on every call that needs the API.
func TestLocalUsers_BadContourURL(t *testing.T) {
	l := newLocal(t, config.Settings{})
	realm := oauth.Realm{Contour: oauth.Contour{Name: "test", Issuer: l.iss.URL(), APIURL: "http://[::1"}, HTTP: l.iss.Client()}
	dir := NewLocalUsers(NewUserTokens(realm, l.store, &strings.Builder{}), config.Settings{}, l.g.Client())
	ctx := context.Background()
	for name, err := range map[string]error{
		"Client":   second(dir.Client(ctx)),
		"Projects": second(dir.Projects(ctx)),
	} {
		if errclass.Of(err) != errclass.Usage {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestLocalUsers_NotSignedIn: every call says how to sign in (C5).
func TestLocalUsers_NotSignedIn(t *testing.T) {
	l := newLocal(t, config.Settings{})
	_ = l.store.Delete(l.iss.URL())
	ctx := context.Background()
	for name, err := range map[string]error{
		"User":     second(l.dir.User(ctx)),
		"Projects": second(l.dir.Projects(ctx)),
		"Cached":   second(l.dir.CachedProjects(ctx)),
		"Scoped":   l.scoped(l.g.Project),
	} {
		if errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "emma-mcp login --contour test") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestLocalUsers_CustomAPIURL is L6: a context with its own API URL is
// refused in user mode; the contour's own URL is not.
func TestLocalUsers_CustomAPIURL(t *testing.T) {
	l := newLocal(t, config.Settings{APIURL: "https://api.example.test/external"})
	ctx := context.Background()
	for name, err := range map[string]error{
		"Client":   second(l.dir.Client(ctx)),
		"User":     second(l.dir.User(ctx)),
		"Projects": second(l.dir.Projects(ctx)),
		"Cached":   second(l.dir.CachedProjects(ctx)),
	} {
		if errclass.Of(err) != errclass.Usage || !strings.Contains(err.Error(),
			"user login works with the standard contours; use a service app for a custom API URL (https://api.example.test/external)") {
			t.Errorf("%s: %v", name, err)
		}
	}
	same := newLocal(t, config.Settings{})
	same.dir = NewLocalUsers(same.dir.tokens, config.Settings{APIURL: same.g.BaseURL()}, same.g.Client())
	if _, err := same.dir.User(ctx); err != nil {
		t.Errorf("the contour's URL: %v", err)
	}
}

// TestLocalUsers_OtherContourAPIURL is L6: a context whose API URL is
// another standard contour's is refused with that contour's name, so the
// user can pick it with --contour.
func TestLocalUsers_OtherContourAPIURL(t *testing.T) {
	l := newLocal(t, config.Settings{APIURL: "https://api.dev.emma.ms/external/"})
	ctx := context.Background()
	for name, err := range map[string]error{
		"Client": second(l.dir.Client(ctx)),
		"User":   second(l.dir.User(ctx)),
	} {
		if errclass.Of(err) != errclass.Usage || !strings.Contains(err.Error(),
			"the context's API URL is the dev API, but this login is for test: pass --contour dev or drop api-url / EMMA_API_URL") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestLocalUsers_SameAPIURL is F13: the context's spelling of the
// contour's API URL (a trailing slash, the scheme or host in upper case) is
// the same API, not a custom one.
func TestLocalUsers_SameAPIURL(t *testing.T) {
	l := newLocal(t, config.Settings{})
	base := l.g.BaseURL()
	for _, spelling := range []string{base + "/", strings.ToUpper(base[:len("http://")]) + base[len("http://"):]} {
		dir := NewLocalUsers(l.dir.tokens, config.Settings{APIURL: spelling}, l.g.Client())
		if _, err := dir.User(context.Background()); err != nil {
			t.Errorf("%s: %v", spelling, err)
		}
	}
}
