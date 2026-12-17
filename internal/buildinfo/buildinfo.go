// Package buildinfo reports the version of emma-mcp.
//
// A release build sets the version with
//
//	go build -ldflags "-X github.com/emma-community/emma-mcp/internal/buildinfo.version=v0.1.0"
//
// Without it, the version recorded by `go install …@vX` is used, and
// "(devel)" when the build records none.
package buildinfo

import "runtime/debug"

// develVersion is the version of a build that records none.
const develVersion = "(devel)"

// version is set at link time with -X; empty means "ask the build info".
var version = ""

// readBuildInfo is debug.ReadBuildInfo, replaced in tests.
var readBuildInfo = debug.ReadBuildInfo

// Info describes the running binary.
type Info struct {
	// Version is the server version, for example "v0.1.0" or "(devel)".
	Version string
	// Commit is the VCS revision the binary was built from, or "".
	Commit string
	// GoVersion is the Go toolchain that built it.
	GoVersion string
}

// Version returns the server version.
func Version() string { return Read().Version }

// Read returns what the binary knows about itself.
func Read() Info {
	info := Info{Version: version}
	bi, ok := readBuildInfo()
	if !ok {
		if info.Version == "" {
			info.Version = develVersion
		}
		return info
	}
	info.GoVersion = bi.GoVersion
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			info.Commit = s.Value
		}
	}
	if info.Version == "" {
		info.Version = bi.Main.Version
	}
	if info.Version == "" {
		info.Version = develVersion
	}
	return info
}

// UserAgent is the product token emma-mcp adds to the SDK's User-Agent,
// "emma-mcp/<version>".
func UserAgent() string { return "emma-mcp/" + Version() }
