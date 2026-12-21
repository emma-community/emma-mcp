// Package remote is the HTTP side of `emma-mcp serve`: a Streamable HTTP MCP
// endpoint that is an OAuth 2.1 resource server (MCP authorization
// spec 2026-07-28).
//
// [NewHandler] returns one http.Handler:
//
//	GET  /healthz                                    200, no sign-in
//	GET  /.well-known/oauth-protected-resource[/mcp] protected-resource metadata (RFC 9728)
//	POST /mcp                                        MCP, stateless, bearer token required
//	GET  /mcp/server-card                            MCP Server Card, public (no card for a "(devel)" build)
//
// The path of the MCP endpoint is the path of the resource URL. A request
// to it must carry a bearer access token that the configured issuer signed
// (keys from its OIDC discovery), that has not expired, whose audience holds
// the resource URL and whose scope holds mcp:read; else 401 with a
// WWW-Authenticate challenge pointing at the metadata (403 for a token
// without mcp:read). A tools/call of a write tool by a caller without
// mcp:write is refused with 403 insufficient_scope, so that the client asks
// the user for it (step-up); every caller lists every tool. The tools never see the caller's token:
// they act with a platform token the server exchanges it for
// ([auth.Exchanger]).
package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/buildinfo"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/discovery"
	"github.com/emma-community/emma-mcp/internal/server"
)

// Config is what the remote server needs.
type Config struct {
	// ResourceURL is the server's own MCP endpoint URL, for example
	// https://mcp.example.com/mcp: the audience every token must carry
	// and the resource of the metadata.
	ResourceURL string
	// IssuerURL is the authorization server, the portal's Keycloak realm
	// (https://…/realms/emma); its OIDC discovery gives the keys and the
	// token endpoint.
	IssuerURL string
	// ExchangeClientID and ExchangeClientSecret are the confidential client
	// the server exchanges tokens as (emma-mcp-server).
	ExchangeClientID, ExchangeClientSecret string
	// API names the platform API: APIURL, else Contour.
	API config.Settings
	// ReadOnly hides every write tool, whatever the caller's scopes.
	ReadOnly bool
	// Version is the server version the Server Card carries; "" means
	// [buildinfo.Version]. A build without one ("(devel)") serves no card.
	Version string
	// Leeway is the clock skew allowed on exp and nbf; 0 means DefaultLeeway.
	Leeway time.Duration
	// HTTPClient, when set, carries the calls to the issuer and the API.
	HTTPClient *http.Client
	// Logger receives the request log; nil discards it.
	Logger *slog.Logger
}

// DefaultLeeway is the clock skew allowed on a token's exp and nbf.
const DefaultLeeway = 30 * time.Second

// maxBody bounds the body of an MCP request.
const maxBody = 4 << 20

// metadataPath is the well-known path of protected-resource metadata.
const metadataPath = "/.well-known/oauth-protected-resource"

// cardType is the media type of the MCP Server Card (ext-server-card).
const cardType = "application/mcp-server-card+json"

// cardMethods are the methods the Server Card route answers.
const cardMethods = "GET, HEAD, OPTIONS"

// NewHandler checks cfg, discovers the issuer and returns the handler of the
// remote server. It fails when the issuer cannot be discovered: the server
// cannot verify a single token without its keys. It also fails when the
// Server Card cannot carry the resource URL (plain http to a host that is
// not loopback); a build without a version serves without the card.
func NewHandler(ctx context.Context, cfg Config) (http.Handler, error) {
	res, err := url.Parse(cfg.ResourceURL)
	if err != nil || (res.Scheme != "https" && res.Scheme != "http") || res.Host == "" || res.RawQuery != "" || res.Fragment != "" {
		return nil, fmt.Errorf("resource URL %q: want an absolute http(s) URL without query or fragment", cfg.ResourceURL)
	}
	if cfg.IssuerURL == "" {
		return nil, errors.New("no issuer URL")
	}
	if cfg.ExchangeClientID == "" || cfg.ExchangeClientSecret == "" {
		return nil, errors.New("no token-exchange client: set its id and secret")
	}
	if cfg.Leeway == 0 {
		cfg.Leeway = DefaultLeeway
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if cfg.Version == "" {
		cfg.Version = buildinfo.Version()
	}
	docs, err := discovery.New(cfg.Version, cfg.ResourceURL)
	if err != nil && !errors.Is(err, discovery.ErrDevelBuild) {
		return nil, err
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	// The key set outlives this call: it refetches keys on an unknown kid.
	octx := oidc.ClientContext(context.WithoutCancel(ctx), hc)
	provider, err := oidc.NewProvider(octx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("discovering the issuer: %w", err)
	}
	endpoint := res.Path
	if endpoint == "" {
		endpoint = "/"
	}
	metaURL := res.Scheme + "://" + res.Host + metadataPath + strings.TrimSuffix(endpoint, "/")
	v := &verifier{
		oidc:     provider.VerifierContext(octx, &oidc.Config{SkipClientIDCheck: true, SkipExpiryCheck: true}),
		resource: cfg.ResourceURL, leeway: cfg.Leeway, now: time.Now, log: log,
	}
	users := auth.NewUsers(auth.NewExchanger(provider.Endpoint().TokenURL, cfg.ExchangeClientID, cfg.ExchangeClientSecret, hc),
		cfg.API, hc)
	// Every caller lists every tool (bar --read-only): a client cannot ask for
	// mcp:write for a tool it never sees, so writeGate's 403 on the call is
	// what makes it step up.
	srv := server.NewRemote(users, server.Options{ReadOnly: cfg.ReadOnly})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, Logger: log, MaxRequestBodyBytes: maxBody})

	var guarded http.Handler = mcpHandler
	if !cfg.ReadOnly {
		guarded = writeGate(metaURL, mcpHandler)
	}
	bearer := mcpauth.RequireBearerToken(v.verify, &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: metaURL, Scopes: []string{auth.ScopeRead}, ClockSkew: cfg.Leeway,
	})

	meta := mcpauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               cfg.ResourceURL,
		AuthorizationServers:   []string{cfg.IssuerURL},
		ScopesSupported:        []string{auth.ScopeRead, auth.ScopeWrite},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "emma",
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle(metadataPath, meta)
	if endpoint != "/" {
		mux.Handle(metadataPath+strings.TrimSuffix(endpoint, "/"), meta)
	}
	mux.Handle(endpoint, bearer(guarded))
	cardPath := strings.TrimSuffix(endpoint, "/") + "/server-card"
	if docs != nil {
		mux.Handle(cardPath, serverCard(docs.CardJSON()))
	} else {
		log.Info("server card not served: this build has no version", "path", cardPath, "version", cfg.Version)
	}
	return accessLog(log, mux), nil
}

// serverCard serves card, the MCP Server Card, to anyone (ext-server-card):
// GET and HEAD with CORS open to every origin, a one-hour public cache and a
// strong ETag (304 on a matching If-None-Match); OPTIONS answers a CORS
// preflight with 204; other methods get 405.
func serverCard(card []byte) http.Handler {
	sum := sha256.Sum256(card)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			h.Set("Access-Control-Expose-Headers", "ETag")
			h.Set("Cache-Control", "public, max-age=3600")
			h.Set("Content-Type", cardType)
			h.Set("ETag", etag)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(card))
		case http.MethodOptions:
			h.Set("Access-Control-Allow-Methods", cardMethods)
			h.Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
			h.Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
		default:
			h.Set("Allow", cardMethods)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

// verifier checks bearer tokens for [mcpauth.RequireBearerToken].
type verifier struct {
	oidc     *oidc.IDTokenVerifier
	resource string
	leeway   time.Duration
	now      func() time.Time
	log      *slog.Logger
}

// verify checks raw: signature (the issuer's keys), issuer, audience (the
// resource URL), exp and nbf (with leeway); then reads sub and scope. The
// answer, and the log, say why a token was refused, never what it held.
func (v *verifier) verify(ctx context.Context, raw string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	tok, err := v.oidc.Verify(ctx, raw)
	if err != nil {
		return nil, v.refuse("signature, issuer or format", err)
	}
	if !oauthex.MatchesResource(tok.Audience, v.resource) {
		return nil, v.refuse("audience", nil)
	}
	now := v.now()
	if tok.Expiry.IsZero() || now.After(tok.Expiry.Add(v.leeway)) {
		return nil, v.refuse("expired", nil)
	}
	var c struct {
		Scope string   `json:"scope"`
		NBF   *float64 `json:"nbf"`
	}
	if err := tok.Claims(&c); err != nil {
		return nil, v.refuse("claims", err)
	}
	if c.NBF != nil && now.Add(v.leeway).Before(time.Unix(int64(*c.NBF), 0)) {
		return nil, v.refuse("not yet valid", nil)
	}
	scopes := strings.Fields(c.Scope)
	return &mcpauth.TokenInfo{
		Scopes: scopes, Expiration: tok.Expiry, UserID: tok.Subject,
		Extra: map[string]any{auth.ExtraCaller: auth.NewCaller(raw, tok.Subject, scopes)},
	}, nil
}

// refuse logs and returns the refusal of a token for reason.
func (v *verifier) refuse(reason string, cause error) error {
	attrs := []any{"reason", reason}
	if cause != nil {
		attrs = append(attrs, "error", cause.Error())
	}
	v.log.Info("token refused", attrs...)
	return fmt.Errorf("%w: %s", mcpauth.ErrInvalidToken, reason)
}

// writeGate refuses with 403 insufficient_scope a tools/call of a write
// tool whose caller lacks mcp:write, so that the client can ask the user
// for it (step-up), and with 400 a body it cannot decode. It runs after the
// bearer check. It is not the scope boundary: server.callContext refuses a
// write tool on the name the SDK decoded, whatever this parse saw.
func writeGate(metaURL string, next http.Handler) http.Handler {
	challenge := fmt.Sprintf(`Bearer error="insufficient_scope", scope="%s %s", resource_metadata=%q`,
		auth.ScopeRead, auth.ScopeWrite, metaURL)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ti := mcpauth.TokenInfoFromContext(r.Context())
		if r.Method != http.MethodPost || ti == nil || slices.Contains(ti.Scopes, auth.ScopeWrite) {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			http.Error(w, "request body too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		write, err := callsWrite(body)
		if err != nil {
			// Fail closed: a body this parse cannot read may still be one the
			// SDK runs. The scope is enforced behind it too (server.callContext).
			http.Error(w, "malformed JSON-RPC body", http.StatusBadRequest)
			return
		}
		if write {
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "insufficient scope: this tool needs mcp:write", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// callsWrite reports whether body, a JSON-RPC message or batch, holds a
// tools/call of a write tool; it fails on a body it cannot decode.
func callsWrite(body []byte) (bool, error) {
	type call struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	var msgs []call
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		if err := json.Unmarshal(body, &msgs); err != nil {
			return false, err
		}
	} else {
		var one call
		if err := json.Unmarshal(body, &one); err != nil {
			return false, err
		}
		msgs = []call{one}
	}
	for _, m := range msgs {
		if m.Method == "tools/call" && server.IsWrite(m.Params.Name) {
			return true, nil
		}
	}
	return false, nil
}

// accessLog logs every request: method, path, status and duration. Never a
// header, a query or a body.
func accessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
			"ms", time.Since(start).Milliseconds())
	})
}

// statusWriter records the status of a response.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Flush passes a flush through, for the event stream.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap gives http.ResponseController the writer underneath.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
