# Changelog

All notable changes to emma-mcp. Versions follow
[Semantic Versioning](https://semver.org/); while emma-mcp is experimental,
releases are pre-releases and any of them may change tools, arguments or
output. A change of what an error code means is listed under Behaviour
changes.

## Unreleased

- Behaviour change: `emma_order_wait` waits 20 seconds by default and at most
  25 (it was 50 and 55); a larger `timeoutSeconds` is refused. A gateway that
  ends requests after 30 seconds cut the longer waits, and the client got no
  answer. An order that takes longer is followed with more calls, as before:
  `done: false` says to call again.

- Behaviour change: `emma-mcp serve` lists the write tools to every signed-in
  caller, not only to one holding `mcp:write`. Calling one without it is
  still 403 `insufficient_scope` (`scope="mcp:read mcp:write"`), which is
  what makes a client ask the user for the scope: a client never asked for a
  tool it could not see. The scope is now also enforced inside the server, on
  the tool name the SDK decoded (an AUTH tool error), and the HTTP gate
  answers a body it cannot decode with 400 instead of passing it on. A
  `--read-only` server's instructions say it has no write tools.

- Behaviour change: the local login uses DPoP (RFC 9449) again, as the
  client `emma-mcp-local` now binds tokens to a DPoP key. Each
  `emma-mcp login` makes its own P-256 key, and every request to the issuer
  (code exchange, refresh, revocation by `logout` and `login`) carries a
  proof of it; a login fails, and keeps nothing, when the issuer did not bind
  the refresh token to the login's key (the access token may be a Bearer
  or a DPoP token). The key is kept with the refresh token, in the keychain
  entry and in the sign-in file alike, which become version 3
  (`dpop_key`). An entry written by an earlier build (version 2, no key)
  is unreadable: run `emma-mcp login` again. Calls to the emma API are
  unchanged (Bearer). `github.com/go-jose/go-jose/v4` is a direct
  dependency again.
- Behaviour change: `emma-mcp login` signs in on the portal's own sign-in
  page (`https://portal.emma.ms`, `https://portal.<contour>.emma.ms`: email
  and password, Google, GitHub, Microsoft) instead of a page served on the
  loopback port, then goes on to the `emma-mcp-local` authorization request
  carried in the `mcp_next` parameter. It needs a portal that carries
  `mcp_next` through the sign-in; without one the login times out with
  nothing stored, and the error says so. The loopback server answers
  `GET /callback` only (a HEAD request is 404 and does not use up the
  callback). `--no-browser` prints the portal URL. The browser must reach
  the loopback port of the machine where `login` runs: over SSH or in a
  container, forward that port.
- `emma-mcp logout` and `emma-mcp login` revoke every readable sign-in of the
  contour (a file entry and a keychain entry can both exist), not only the
  one in use. A net error other than a failed dial no longer counts as "no
  keychain".

- Behaviour change: `emma-mcp login` works on a machine with no system keychain (headless Linux, WSL,
  containers: no D-Bus session or no Secret Service; an entry too big for
  the platform's keychain), where a browser can reach the loopback port (the
  file is no way to sign in with no browser on the machine): the sign-in is then kept in a file readable by
  your user only, in `<user config dir>/emma-mcp/logins`, with a warning
  on stderr, the way `gh` and `gcloud` do. A sign-in in the keychain is
  used as before; a later login that reaches the keychain removes the
  file, and `emma-mcp logout` removes both. A keychain that is there but
  locked, gives no answer or refuses still stops `login` and `logout`
  with its error, and nothing goes to the file. A sign-in file that cannot
  be read is reported as `cannot read the stored sign-in (<path>)`.
- The repository is public. Its history starts here; the earlier,
  private history is not part of it.
- emma-go-sdk-v3 v0.4.0 → v0.5.0, the SDK's first public release. Building
  from source no longer needs `GOPRIVATE` or access to a private repository,
  and CI no longer reads the `EMMA_SDK_READ_TOKEN` secret. The SDK's API is
  unchanged for emma-mcp; nothing in tools/list changes.
- `internal/leakcheck` fails the tests when a tracked file names emma's
  private repositories, internal hosts or internal planning; comments, help
  text and test fixtures no longer do. The `--resource-url` examples now use
  `https://mcp.example.com/mcp`. No tool, argument or output changes.
- Behaviour change: the local login no longer uses DPoP. Code exchange,
  refresh and revocation are plain Bearer token requests, and the keychain
  entry (version 2) holds only the refresh token and its session id.
  Sign-ins made with a development build need a new `emma-mcp login`: their
  entry (version 1, with a `dpop_key`) is unreadable.
  `github.com/go-jose/go-jose/v4` is no longer a direct dependency.
- emma-go-sdk-v3 v0.3.0 → v0.4.0. The outputSchema of `emma_instance_get`
  and `emma_instances_list` gains `configurationLinks` (the instance's
  configuration links, as the broker gives them); nothing else in
  tools/list changes. A gateway's error page in place of the platform's
  answer (an HTML 502 labelled JSON) is now reported as the HTTP answer it
  is: `UNKNOWN` with `details.status` (502), `details.reason`
  `NO_USABLE_ANSWER` and the start of the page as `details.bodyPreview`;
  before, the message said `undecodable api answer` and gave no status.
- A plan's line may name a configuration (a Kubernetes cluster's node
  group) in its `links`: `counterpartConfigurationId`,
  `counterpartProductKey`, `configuration` and `linkAttributes`, on the
  `FROM` side, as the broker takes them. `emma_plan_check` and
  `emma_plan_create` send them as written (they passed through untyped
  before; a test now holds it). A price quote of a template's lines
  (`emma_cheapest`) would send a configuration link under the line's
  `links`, every other link staying a parent; templates hold none today.
  tools/list does not change. Copied from emma-cli-v3 (branch
  no-tickets/sdk-v0.4.0 cfea2f6).
- `emma_plan_check` and `emma_plan_create` send a number given for an
  attribute the catalogue types as a string as its text (`customerKey: 20940`
  → `"20940"`); the catalogue refused it before with
  `INVALID_PRODUCT_ATTRIBUTE_TYPE`. They read the definition of each product
  whose line holds a number; one that cannot be read leaves the line as
  written. `emma_product_template` does the same for the values it sets on
  the product's line. A plan's numbers keep the digits the client wrote
  (`12345678901234567890` was sent as `12345678901234567000`), and a number
  turned into text is written in plain digits, never as `1e+21`. Copied from
  emma-cli-v3 (origin/main 873f642).
- `emma_product_template` with `provider` DO or EMMA: the template fills
  `connectorName` with the connector the platform orders through
  (`digitalocean`, `cloudstack`), read from the project's orderable
  providers, and so finds the DO provider account; before, it wrote the
  lower-cased code (`do`, `emma`) and the platform refused the plan with
  HTTP 422 `ERR_CONFIGURATION_DRIFT`. If that read fails, the lower-cased
  code is used as before. A template also states each link once: the
  platform may give one edge from both ends (DigitalOcean: each `sg-rule-*`
  line's edge to its security group, and the group's dependent link to the
  rule), and plan check refused a plan holding both with HTTP 400
  `ERR_VALIDATION`. Copied from emma-cli-v3 (origin/main 873f642).
- `golang.org/x/sys` v0.41.0 → v0.44.0 (GO-2026-5024, not reachable
  from emma-mcp); `make vuln` runs govulncheck v1.11.0, since v1.1.4
  panics on Go 1.27 code.
- go-sdk v1.9.0 → v1.9.1: an integer argument sent as `3.0` or `1e2`
  (`limit`, `perPlace`) is accepted; v1.9.0 refused it after the schema
  check. Go 1.27 (toolchain go1.27.5) is required to build; golangci-lint
  v2.16.0 in CI.
- `emma-mcp serve` serves the MCP Server Card at `<endpoint>/server-card`
  (`/mcp/server-card` for a resource URL ending in `/mcp`), without sign-in:
  `GET` and `HEAD` with `Content-Type: application/mcp-server-card+json`,
  `Access-Control-Allow-Origin: *`, `Cache-Control: public, max-age=3600`
  and a strong `ETag` (`304` on a matching `If-None-Match`); `OPTIONS`
  answers a CORS preflight with `204`; other methods get `405`. A `(devel)`
  build serves no card and logs that once at start.
- Behaviour change: a versioned `emma-mcp serve` refuses a plain `http` resource URL
  whose host is not `localhost` or a loopback address, as `registry-json`
  does, since the Server Card carries that URL.
- `emma-mcp registry-json --resource-url <url>` (or `EMMA_MCP_RESOURCE_URL`)
  prints the MCP Registry `server.json` (schema 2025-12-11) of this build:
  name `ms.emma/mcp`, title `emma`, description, website, the build's
  version and one `streamable-http` remote at the URL. The URL must be
  `https` (plain `http` only for localhost and loopback addresses); a
  `(devel)` build refuses. The new package `internal/discovery` builds it
  and the MCP Server Card (ext-server-card@28db12c) from one source; the
  card lists protocol versions 2026-07-28, 2025-11-25, 2025-06-18 and
  2025-03-26, the ones the stateless handler is tested to serve over
  Streamable HTTP. Both documents are tested against
  the upstream schemas (vendored under `internal/discovery/testdata`) with
  `github.com/google/jsonschema-go`, already a dependency.

- Behaviour change: the server's MCP name (`serverInfo.name`, as `initialize`
  and `server/discover` report it) is `ms.emma/mcp`, was `emma-mcp`, in
  stdio and serve modes; the title stays `emma`. Clients that key on the
  server name see the new one. The binary, the keychain service of saved
  sign-ins, the Keycloak clients and the User-Agent keep `emma-mcp`.
- `emma-mcp login` and `emma-mcp logout`: sign in to emma in the browser
  (authorization code with PKCE S256 on a loopback port, public client
  `emma-mcp-local`, `offline_access`), per contour (`--contour` dev,
  staging or prod, else the current context's: its API URL first, then its
  `contour`, else prod; a custom API URL needs `--contour`), `--config`,
  `--no-browser`. Calls to the issuer time out after 30 s; a best-effort
  revocation after 10 s.
  Only the refresh token and its session id are kept, in the
  system keychain
  (service `emma-mcp`, account = issuer URL, via
  `github.com/zalando/go-keyring`); logout and a new login revoke the old
  sign-in. New direct dependencies: `golang.org/x/oauth2` (was indirect) and
  `github.com/zalando/go-keyring` (with `godbus/dbus` and `wincred`).
- `emma-mcp stdio` acts as the signed-in user, with the remote-mode tool set
  (`project` argument, `emma_projects_list`), unless service-app
  credentials are set in the environment, a context is named, or no login is
  stored and the current context has credentials; the choice is printed once
  on stderr. New flag `--contour`. One shared token refresh per process;
  the user's project list is read once and kept.
- Behaviour change: with no service-app credentials and no login, `stdio`
  now serves the user-mode tool set (a `project` argument on every tool that
  acts in a project, `emma_projects_list`) instead of the service-app set,
  so the client's tools/list changes; every call answers `AUTH` until
  `emma-mcp login`. The no-credentials `AUTH` message of a service app
  first names its own fixes (both `EMMA_CLIENT_ID` and `EMMA_CLIENT_SECRET`,
  or `emma auth login`), then how to act as yourself instead (remove them
  and `--context` / `EMMA_CONTEXT`, run `emma-mcp login`).
- `emma-mcp serve`, remote mode: Streamable HTTP (stateless) at the path of
  `--resource-url`, an OAuth 2.1 resource server for the portal's Keycloak.
  Bearer access tokens are verified by the server (issuer's JWKS, `iss`,
  `exp`/`nbf` with 30 s leeway, `aud` holding the resource URL); anything
  else is 401 with a `resource_metadata` challenge. Protected-resource
  metadata (RFC 9728) at `/.well-known/oauth-protected-resource[/mcp]`,
  `/healthz` without sign-in. Scope `mcp:read` is needed for anything;
  without `mcp:write` the write tools are hidden and a call of one is 403
  `insufficient_scope`. The platform is called with a token from Keycloak
  standard token exchange as `emma-mcp-server`
  (`EMMA_MCP_EXCHANGE_CLIENT_ID`, `EMMA_MCP_EXCHANGE_CLIENT_SECRET`), cached
  per user token, never with the user's own. JSON logs on stderr without
  tokens; graceful shutdown on SIGTERM. See README, Remote mode.
- Remote mode only: a required `project` argument on every tool that acts
  in a project, tool `emma_projects_list` (the user's projects, paged), and
  `emma_whoami` answering who the user is (company, user id, email,
  scopes). Local mode is unchanged.
- emma-go-sdk-v3 v0.2.1 → v0.3.0 (`WithScope`, `Client.Projects`); new
  dependency `github.com/coreos/go-oidc/v3` (with `go-jose/v4`) for OIDC
  discovery and token signature checks.
- `emma-mcp stdio`: an MCP server over stdin and stdout (spec 2026-07-28 via
  go-sdk v1.9.0) acting as the service app of an emma CLI v3 context, with
  the environment overrides of the CLI. `--read-only` hides every write tool.
- `emma-mcp version`.
- Tool `emma_whoami`: company, project group, project and permission level.
- Catalogue and lookup tools, all read-only, copied from the CLI's
  `emma product` and `emma provider` commands:
  - `emma_products_list`: the products, paged with `limit` (default 20, max
    100) and an opaque `cursor`;
  - `emma_product_get`: a product, the JSON Schema of its attributes and,
    with `shapes {attributes, where}`, their valid combinations;
  - `emma_product_template`: a starter plan of a product with its members and
    prerequisites, linked, its provider account filled, and `needs` listing
    the values still to fill; `provider`, `location`, `name`, `attributes`
    and `use` as the CLI's `--provider`, `--location`, `--name`, `--set` on
    the product's line and `--use`. A placed `providerComputeType` also
    fills the `cpuType`, `cpuCount` and `ramSizeMb` that type fixes, unless
    `attributes` sets them, and a machine that takes an SSH key lists
    `customerKey` in `needs` unless `attributes` names it or `sshKeyId`
    (unlike CLI v0.1.0, whose template kept the default STANDARD `cpuType`
    and left the key to plan check). Every `subnetwork` line it creates
    lists `addressSpace` in `needs`: plan check accepts a subnetwork without
    one, but Hetzner refuses it after the order is placed;
  - `emma_compute_types`: the compute types sold at a location, cheapest
    first;
  - `emma_cheapest`: the 10 cheapest places and machines with their monthly
    price, `perPlace` machines per place;
  - `emma_provider_accounts`: the provider account of each orderable
    provider and connector.
- Plan, preset, instance and order reads, all read-only, copied from the
  CLI's `emma plan`, `emma preset`, `emma instance` and `emma order`
  commands; lists page with `limit` and `cursor`, filters are typed enums:
  - `emma_plans_list` and `emma_plan_get` (lines, price, limit verdicts,
    blockers, `projectionToken`);
  - `emma_presets_list` (`types`, `statuses`, `key`) and `emma_preset_get`;
  - `emma_instances_list` (`products`, `statuses`, `tags` with the CLI's
    AND/OR semantics) and `emma_instance_get`, which folds in the
    operations possible now (`emma instance operations`);
  - `emma_orders_list` (`stages`, `sources`, `planId`, `query`) and
    `emma_order_get`, which folds in the changes per instance
    (`emma order changes`);
  - `emma_order_wait`: waits up to `timeoutSeconds` (default 20, at most 25)
    and returns `{order, done}`, sending a progress notification at every
    status read when the client gave a progress token; a finished order
    returns at once, a failed or partial_failure order is `ORDER_FAILED`
    with `{orderId, status, statusReason}`, an order still running at the
    timeout is `done: false`, and one stuck in accept_failed for 3 minutes
    since it was placed is `TIMEOUT` with reason `ORDER_ACCEPT_STALLED`.
- The plan check and the writes, copied from the CLI's `emma plan`,
  `emma preset` and `emma instance` commands (emma-cli-v3 origin/main
  b5a4a09); `--read-only` hides the seven writes and keeps
  `emma_plan_check`, 17 tools of 24:
  - `emma_plan_check` (read-only): the plan as it would be, saving nothing;
    `plan` is the CLI's plan file as a JSON object, the plan
    `emma_product_template` returns;
  - `emma_plan_create`: saves the plan; `{plan}` with price, limits,
    prerequisites, blockers and `projectionToken`;
  - `emma_plan_order` (**paid**): orders a saved plan with its
    `projectionToken` and returns `{order}` at once. A plan that cannot be
    ordered is `PLAN_NOT_EXECUTABLE` `{planId, blockers}`; a token that is
    not the plan's, or the broker's 409, is `PLAN_CHANGED` with
    `details.plan`, the plan as it is now, and nothing is ordered; an
    unknown outcome is `UNKNOWN` with `details.idempotencyKey`, `planId` and
    `projectionToken`. `idempotencyKey` replays it: the broker answers the
    order placed under the key, not a second one;
  - `emma_plan_delete` and `emma_preset_delete` (destructive, idempotent);
    a delete whose outcome is unknown is `UNKNOWN` with reason
    `OUTCOME_UNKNOWN` and the id;
  - `emma_preset_create`: the CLI's preset file as a JSON object, placed in
    the project when it names no scope;
  - `emma_instance_action` (`pause`, `resume`, `reboot`) and
    `emma_instance_delete` (destructive): `{action, order}` at once, with an
    optional `idempotencyKey`; an absent instance is `NOT_FOUND` and
    nothing is ordered.
- Failed calls are `isError` results with `{code, message, hint, details}`;
  codes `USAGE`, `AUTH`, `TIMEOUT`, `ORDER_FAILED`, `UNKNOWN` and the
  platform's refusal codes, classified as the CLI's exit codes.
- Output schemas are shallow: two levels of properties, deeper objects and
  arrays without an inner schema; `structuredContent` is still the full
  object (`tools/list` 82 KB → 43 KB).
