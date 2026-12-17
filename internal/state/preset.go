package state

// Copied from emma-cli-v3 internal/cli/preset.go (origin/main ec5c3bd):
// scopeText. The commands and the preset file reader (create) are left out.

import emma "github.com/emma-community/emma-go-sdk-v3"

// ScopeText is the level a preset is placed at, or "-".
func ScopeText(p emma.Preset) string {
	if p.ScopeLevel == nil {
		return "-"
	}
	return string(*p.ScopeLevel)
}
