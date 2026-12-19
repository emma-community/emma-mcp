// Package leakcheck guards the published tree: no committed file may name
// emma's private repositories, code, internal hosts or internal tracking.
package leakcheck

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// self is this file: it spells the patterns, so it is not scanned.
const self = "internal/leakcheck/leakcheck_test.go"

// patterns match references that must never be published. They are the same
// patterns emma-go-sdk-v3 guards its tree with; keep the two in step.
var patterns = []*regexp.Regexp{
	// ticket keys and design-corpus identifiers (PM-1234, FR-12, D-7, OQ-01)
	regexp.MustCompile(`\b(?:PM|DEVOPS|DATA|QA|FR|ADR|BR|FL|SB|CTR|OQ|FAS|CMN|UC|DR|NC|SEC|SYS|INV|ND|CLI|D)-[0-9]+\b`),
	// emma's private GitHub organisation, in any spelling: bare slug, https,
	// ssh (git@github.com:emma-platform/...) and raw.githubusercontent.com
	regexp.MustCompile(`(?i)\bemma-platform[/:][A-Za-z0-9._/-]*`),
	// the private service repositories by name
	regexp.MustCompile(`\b(?:order-broker-service|order-preset-service|gateway-contracts|catalog-service|customer-gateway)\b`),
	// internal planning: "ticket 05", "research 01", "premise 12", and the
	// planning documents themselves (artefacts/TOOLS.md)
	regexp.MustCompile(`(?i)\b(?:ticket|research|premise)s? [0-9]+\b`),
	regexp.MustCompile(`\bartefacts/[A-Za-z0-9._/-]+`),
	// design decisions cited by bare id (D11, OQ1)
	regexp.MustCompile(`\b(?:D|OQ)[0-9]{1,3}\b`),
	// pull request and issue references into other repositories (broker #952)
	regexp.MustCompile(`\b[a-z][a-z-]* #[0-9]+\b`),
	// source evidence: Java files and "@ <sha>" pins
	regexp.MustCompile(`\b[A-Za-z0-9_/.-]+\.java\b`),
	regexp.MustCompile(`@ [0-9a-f]{7,40}\b`),
	// emma's dev and staging service hosts; each environment's API, sign-in
	// and portal hosts (api.dev.emma.ms, auth.staging.emma.ms,
	// portal.dev.emma.ms), which the --contour flag targets, are fine
	regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:dev|staging)\.emma\.ms\b`),
}

// leaks returns the distinct internal references in b, sorted.
func leaks(b []byte) []string {
	seen := map[string]bool{}
	for _, re := range patterns {
		for _, m := range re.FindAll(b, -1) {
			s := string(m)
			if l := strings.ToLower(s); (strings.HasPrefix(l, "api.") || strings.HasPrefix(l, "auth.") || strings.HasPrefix(l, "portal.")) && strings.Count(l, ".") == 3 && strings.HasSuffix(l, ".emma.ms") {
				continue
			}
			seen[s] = true
		}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestLeaks(t *testing.T) {
	org := "emma-" + "platform"
	cases := map[string]struct {
		in   string
		want []string
	}{
		"ticket and corpus keys": {"see " + "PM" + "-1234 and " + "ADR" + "-047", []string{"ADR" + "-047", "PM" + "-1234"}},
		"https link":             {"<https://github.com/" + org + "/svc/tree/abc/docs>", []string{org + "/svc/tree/abc/docs"}},
		"bare slug":              {"from " + org + "/svc@v1.0.0:api.yaml", []string{org + "/svc"}},
		"ssh remote":             {"git@github.com:" + org + "/svc.git", []string{org + "/svc.git"}},
		"raw content":            {"raw.githubusercontent.com/" + org + "/svc/main/a.yaml", []string{org + "/svc/main/a.yaml"}},
		"service repo name":      {"a clone of order-" + "broker-service", []string{"order-" + "broker-service"}},
		"planning refs":          {"(" + "ticket 05, " + "research 03, " + "Premise 12)", []string{"Premise 12", "research 03", "ticket 05"}},
		"bare decision ids":      {"rows " + "D11" + ", OQ" + "1", []string{"D11", "OQ1"}},
		"cross-repo refs":        {"broker " + "#952 and gateway " + "#589", []string{"broker #952", "gateway #589"}},
		"source evidence":        {"src/main/Route" + ".java:217-225 @ c6b8199", []string{"@ c6b8199", "src/main/Route.java"}},
		"internal hosts":         {"https://order-fulfillment-service.dev.emma.ms/v3, EMMA-MCP.Staging.emma.ms, auth.x.dev.emma.ms", []string{"EMMA-MCP.Staging.emma.ms", "auth.x.dev.emma.ms", "order-fulfillment-service.dev.emma.ms"}},
		"planning documents":     {"(artefacts/" + "TOOLS.md, Reads) and CLI" + "-2", []string{"CLI" + "-2", "artefacts/" + "TOOLS.md"}},
		"public and harmless": {"https://api.dev.emma.ms/external, api.staging.emma.ms, API.emma.ms, https://auth.dev.emma.ms/auth/realms/emma, https://portal.dev.emma.ms, portal.staging.emma.ms, UTF-8, ISO-8601, CUDA-12, a-1, " +
			"github.com/emma-community/emma-go-sdk-v3, version 2, pr#3", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := leaks([]byte(c.in))
			if len(got) == 0 && len(c.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("leaks(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// TestCommittedTreeHasNoInternalReferences scans every tracked text file.
func TestCommittedTreeHasNoInternalReferences(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := filepath.Join("..", "..")
	out, err := exec.CommandContext(t.Context(), "git", "-C", root, "ls-files", "-z").Output() //nolint:gosec // git, on this checkout
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}
	files := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	scanned := 0
	for _, f := range files {
		if f == "" || f == self {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, f)) //nolint:gosec // a file git tracks here
		if err != nil {
			if os.IsNotExist(err) {
				continue // deleted in the working tree, not yet committed
			}
			t.Fatal(err)
		}
		if bytes.IndexByte(b, 0) >= 0 {
			continue // binary
		}
		scanned++
		if l := leaks(b); len(l) > 0 {
			t.Errorf("%s: internal references: %s", f, strings.Join(l, ", "))
		}
	}
	// The tree holds well over a hundred sources, fixtures and docs; a broken
	// listing must not pass as clean.
	if scanned < 100 {
		t.Fatalf("scanned only %d files", scanned)
	}
}
