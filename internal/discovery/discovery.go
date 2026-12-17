// Package discovery describes emma-mcp to clients before they connect: the
// MCP Server Card (modelcontextprotocol/ext-server-card@28db12c, SEP-2127)
// and the official MCP Registry server.json (schema 2025-12-11).
//
// Both documents come from one source, [New]: the server's name and title
// (as serverInfo reports them), its version, a short description, the
// website, and one streamable-http remote at the resource URL. The card adds
// the protocol versions that remote serves; server.json has no field for
// them.
package discovery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/server"
)

// Schema URLs the documents name in $schema.
const (
	CardSchema   = "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json"
	ServerSchema = "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json"
)

// Fixed values of both documents.
const (
	// Description is at most 100 characters, as both schemas require.
	Description = "Plan, price and order VMs across clouds through your emma account."
	WebsiteURL  = "https://docs.emma.ms/"
	// TransportStreamableHTTP is the type of the one remote.
	TransportStreamableHTTP = "streamable-http"
)

// firstStreamableHTTP is the first protocol revision that defines the
// Streamable HTTP transport. Older revisions speak HTTP+SSE (a GET event
// stream announcing a POST endpoint), which the stateless handler of
// `emma-mcp serve` does not serve: it answers GET with 405.
const firstStreamableHTTP = "2025-03-26"

// ErrDevelBuild is returned for a build without a version: no document may
// carry "(devel)" or an empty version.
var ErrDevelBuild = errors.New("this build has no version (\"(devel)\"): build a release with the version stamped in")

// Document is a Server Card or a server.json. Both share these fields; only
// the card's remote lists protocol versions.
type Document struct {
	Schema      string   `json:"$schema"`
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	WebsiteURL  string   `json:"websiteUrl"`
	Remotes     []Remote `json:"remotes"`
}

// Remote is an endpoint of the server.
type Remote struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	// SupportedProtocolVersions is set in the card only, newest first.
	SupportedProtocolVersions []string `json:"supportedProtocolVersions,omitempty"`
}

// Documents are the Server Card and server.json of one build at one
// resource URL. The zero value is not usable; use [New].
type Documents struct {
	card                 Document
	cardJSON, serverJSON []byte
}

// New returns the documents of the server version at resourceURL, the
// public URL of its MCP endpoint (serve's --resource-url).
//
// It fails with [ErrDevelBuild] when version is "(devel)" or empty, and when
// resourceURL is not an absolute https URL with a host and no query,
// fragment, user info or white space. Plain http is allowed only for a
// loopback host (localhost, 127.0.0.0/8, ::1), for local runs: the Server
// Card spec requires HTTPS in production and the Registry refuses private
// remotes.
func New(version, resourceURL string) (*Documents, error) {
	if version == "" || version == "(devel)" {
		return nil, ErrDevelBuild
	}
	if err := checkURL(resourceURL); err != nil {
		return nil, err
	}
	base := Document{
		Name: server.Name, Title: server.Title, Version: version,
		Description: Description, WebsiteURL: WebsiteURL,
	}
	card, srv := base, base
	card.Schema = CardSchema
	card.Remotes = []Remote{{Type: TransportStreamableHTTP, URL: resourceURL, SupportedProtocolVersions: protocolVersions()}}
	srv.Schema = ServerSchema
	srv.Remotes = []Remote{{Type: TransportStreamableHTTP, URL: resourceURL}}
	return &Documents{card: card, cardJSON: encode(card), serverJSON: encode(srv)}, nil
}

// Card returns the Server Card. The caller may change the copy.
func (d *Documents) Card() Document {
	c := d.card
	c.Remotes = []Remote{d.card.Remotes[0]}
	c.Remotes[0].SupportedProtocolVersions = slices.Clone(c.Remotes[0].SupportedProtocolVersions)
	return c
}

// CardJSON returns the Server Card as indented JSON ending in a newline; the
// bytes are the same on every call.
func (d *Documents) CardJSON() []byte { return slices.Clone(d.cardJSON) }

// ServerJSON returns the Registry server.json as indented JSON ending in a
// newline.
func (d *Documents) ServerJSON() []byte { return slices.Clone(d.serverJSON) }

// protocolVersions are the protocol versions the stateless Streamable HTTP
// handler serves, newest first: those of the SDK that define the transport.
// TestRemote_ProtocolVersions in internal/remote proves each handshake.
func protocolVersions() []string {
	return slices.DeleteFunc(mcp.SupportedProtocolVersions(), func(v string) bool { return v < firstStreamableHTTP })
}

// checkURL checks a resource URL; see [New].
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || strings.IndexFunc(raw, unicode.IsSpace) >= 0 || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("resource URL %q: want an absolute https URL with a host and no query, fragment, user info or space", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopback(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("resource URL %q: want https (http only for localhost)", raw)
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// encode marshals a document; it cannot fail, the types are plain strings.
func encode(d Document) []byte {
	b, _ := json.MarshalIndent(d, "", "  ")
	return append(b, '\n')
}
