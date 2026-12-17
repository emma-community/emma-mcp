package buildinfo

import (
	"runtime/debug"
	"testing"
)

func stub(t *testing.T, linked string, bi *debug.BuildInfo) {
	t.Helper()
	oldV, oldR := version, readBuildInfo
	t.Cleanup(func() { version, readBuildInfo = oldV, oldR })
	version = linked
	readBuildInfo = func() (*debug.BuildInfo, bool) { return bi, bi != nil }
}

func TestRead(t *testing.T) {
	full := &debug.BuildInfo{
		GoVersion: "go1.26.0",
		Main:      debug.Module{Version: "v3.0.1"},
		Settings:  []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: "abc123"}},
	}
	tests := []struct {
		name   string
		linked string
		bi     *debug.BuildInfo
		want   Info
	}{
		{"ldflags win", "v3.2.0", full, Info{Version: "v3.2.0", Commit: "abc123", GoVersion: "go1.26.0"}},
		{"build info", "", full, Info{Version: "v3.0.1", Commit: "abc123", GoVersion: "go1.26.0"}},
		{"no module version", "", &debug.BuildInfo{GoVersion: "go1.26.0"}, Info{Version: "(devel)", GoVersion: "go1.26.0"}},
		{"no build info", "", nil, Info{Version: "(devel)"}},
		{"no build info, linked", "v3.0.0", nil, Info{Version: "v3.0.0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub(t, tt.linked, tt.bi)
			if got := Read(); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestUserAgent(t *testing.T) {
	stub(t, "v3.0.0", nil)
	if got := UserAgent(); got != "emma-mcp/v3.0.0" {
		t.Errorf("got %q", got)
	}
	if got := Version(); got != "v3.0.0" {
		t.Errorf("got %q", got)
	}
}
