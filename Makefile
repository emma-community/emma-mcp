GO ?= go

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "(devel)")
LDFLAGS = -X github.com/emma-community/emma-mcp/internal/buildinfo.version=$(VERSION)
# Hand-written packages: main (one line of wiring) and the test-only fake
# gateway are left out of the coverage gate. -coverpkg counts a line as
# covered by the tests of any package: the server's tests drive auth and
# toolerr through a real MCP client.
COVER_PKGS = $(shell $(GO) list ./internal/... | grep -v '/testutil')
COVER_PKGS_CSV = $(shell $(GO) list ./internal/... | grep -v '/testutil' | paste -sd, -)

COVER_MIN = 90.0

.PHONY: all build emma-mcp vet test cover lint tidy-check inspect snapshot release-check vuln actionlint check-pins check-sdk-pin

all: build vet lint test cover check-pins

GO_MOD ?= go.mod

build:
	$(GO) build ./...

# The emma-mcp binary, with the version stamped in.
emma-mcp:
	$(GO) build -ldflags "$(LDFLAGS)" -o emma-mcp .

vet:
	$(GO) vet ./...

test:
	$(GO) test -race ./...

cover:
	$(GO) test -race -covermode=atomic -coverpkg=$(COVER_PKGS_CSV) -coverprofile=coverage.out $(COVER_PKGS)
	$(GO) tool cover -func=coverage.out | tail -1
	@$(GO) tool cover -func=coverage.out | awk -v min=$(COVER_MIN) '/^total:/ { sub("%","",$$3); if ($$3+0 < min) { printf "coverage %s%% is below %s%%\n", $$3, min; exit 1 } }'

lint:
	golangci-lint run ./...

tidy-check:
	$(GO) mod tidy -diff

# Lists the tools through the MCP Inspector CLI (needs Node.js).
inspect: emma-mcp
	npx -y @modelcontextprotocol/inspector --cli ./emma-mcp stdio --method tools/list

# Release config (.goreleaser.yaml). Needs goreleaser v2 on PATH.
release-check:
	goreleaser check

# Every release target into dist/, archives and checksums, nothing published.
snapshot:
	goreleaser release --snapshot --clean

# Known vulnerabilities in the dependencies and the standard library.
vuln:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

# Lints .github/workflows.
actionlint:
	$(GO) run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7

# Every "uses:" of a workflow names a 40-character commit SHA.
check-pins:
	@bad=$$(grep -HnE '^[[:space:]-]*uses:' .github/workflows/*.yml | grep -vE 'uses:[[:space:]]+[^@[:space:]]+@[0-9a-f]{40}([[:space:]]|$$)' || true); \
	if [ -n "$$bad" ]; then echo "unpinned actions:"; echo "$$bad"; exit 1; fi

# A release names the SDK by tag, never by pseudo-version (a branch commit):
# go.mod must not require emma-go-sdk-v3 at vX.Y.Z-0.yyyymmddhhmmss-abcdefabcdef.
# CI runs it on main and on tags; a pull request may pin a commit while the
# SDK change it needs is in review.
check-sdk-pin:
	@bad=$$(grep -E 'emma-go-sdk-v3[[:space:]]+v[^[:space:]]*[-.][0-9]{14}-[0-9a-f]{12}' $(GO_MOD) || true); \
	if [ -n "$$bad" ]; then echo "$(GO_MOD) pins the SDK to a pseudo-version; tag the SDK and require the tag:"; echo "$$bad"; exit 1; fi
