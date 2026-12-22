# emma-mcp

> **Experimental.** Tools, arguments and output may change in any `v0.x`
> pre-release.

`emma-mcp` is an [MCP](https://modelcontextprotocol.io) server for the **emma
new-architecture customer API**, built on
[`emma-go-sdk-v3`](https://github.com/emma-community/emma-go-sdk-v3) and the
official [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk). It
targets MCP spec revision 2026-07-28 and negotiates older revisions down to
2024-11-05.
In both modes it names itself `ms.emma/mcp` (title `emma`) in
`serverInfo`, as `initialize` and `server/discover` report it; the binary,
the keychain service and the Keycloak clients keep the name `emma-mcp`.

One binary, two modes with the same tools:

| Command | What it does |
| --- | --- |
| `emma-mcp stdio` | local mode: serves one MCP client over stdin and stdout, as you (`emma-mcp login`) or as a service app |
| `emma-mcp login` | signs you in to emma in the browser, for `stdio` ([Credentials](#credentials)) |
| `emma-mcp logout` | signs you out and removes the stored sign-in |
| `emma-mcp serve` | remote mode: serves MCP over Streamable HTTP, as the signed-in portal user ([Remote mode](#remote-mode)) |
| `emma-mcp registry-json` | prints the MCP Registry `server.json` of this build ([MCP Registry server.json](#mcp-registry-serverjson)) |
| `emma-mcp version` | prints the emma-mcp, SDK and Go versions |

## Tools

| Tool | Kind | What it returns |
| --- | --- | --- |
| `emma_whoami` | read | company, project group, project and permission level of the credentials |
| `emma_products_list` | read | the products, a page at a time (`limit`, opaque `cursor` → `nextCursor`) |
| `emma_product_get` | read | a product, the JSON Schema of its attributes and, with `shapes`, the valid combinations of some of them |
| `emma_product_template` | read | a starter plan with its whole topology (`{plan, needs, reused}`); `provider`/`location` place it, `attributes` set the product's own values, `use` links running instances |
| `emma_compute_types` | read | the compute types sold at one location, cheapest first |
| `emma_cheapest` | read | the 10 cheapest places and machines for a product, with the monthly price |
| `emma_provider_accounts` | read | the provider account each orderable provider and connector orders with |
| `emma_plans_list` | read | the plans saved in the project, a page at a time |
| `emma_plan_get` | read | a saved plan: lines, price, limit verdicts, blockers, `isExecutable` and the `projectionToken` ordering it takes |
| `emma_plan_check` | read | the plan as it would be (price, limit verdicts, added prerequisites, blockers); saves nothing, so `--read-only` keeps it |
| `emma_plan_create` | write | saves a plan: id, price, limit verdicts, prerequisites, blockers and its `projectionToken`; orders nothing |
| `emma_plan_order` | write, **paid** | orders a saved plan with its `projectionToken` and returns the order at once; a changed plan is `PLAN_CHANGED` with `details.plan`, a blocked one `PLAN_NOT_EXECUTABLE`; optional `idempotencyKey` to replay an `UNKNOWN` outcome |
| `emma_plan_delete` | write, destructive | deletes a saved plan (no resources are touched) |
| `emma_presets_list` | read | the presets, filtered by `types`, `statuses` and `key`, a page at a time |
| `emma_preset_get` | read | a preset at its current version, with its definition |
| `emma_preset_create` | write | saves a preset (the CLI's preset file as a JSON object), in this project unless a scope is given |
| `emma_preset_delete` | write, destructive | deletes a preset; orders placed from it are untouched |
| `emma_instances_list` | read | the product instances, filtered by `products`, `statuses` and `tags` (`KEY:VALUE` or `KEY`; keys AND, values of one key OR), a page at a time |
| `emma_instance_get` | read | a product instance and the operations it offers now, each eligible or not and why (`{instance, operations}`) |
| `emma_instance_action` | write | `pause`, `resume` or `reboot` an instance: the order at once (`{action, order}`); optional `idempotencyKey` |
| `emma_instance_delete` | write, destructive | deletes an instance: the deletion order at once; an absent instance is `NOT_FOUND` and nothing is ordered |
| `emma_orders_list` | read | the orders, newest first, filtered by `stages`, `sources`, `planId` and `query`, a page at a time |
| `emma_order_get` | read | an order's status, stage and reason, and what it did to each product instance (`{order, changes}`) |
| `emma_order_wait` | read | waits up to `timeoutSeconds` (default 20, at most 25) for an order to end, with progress notifications: `{order, done}`; a failed order is `ORDER_FAILED`, a timeout is `done: false` |

Lists take `limit` (1–100, default 20) and the opaque `cursor` of the
previous page's `nextCursor`. Filters are enums in the input schema, upper
case as the API takes them.

Every tool returns `structuredContent` that matches its `outputSchema`, plus
one line of text. A failed call is an `isError` result whose
`structuredContent` is `{code, message, hint, details}`; each `outputSchema`
is `anyOf` the tool's result and this error object, because clients such as
the TypeScript SDK validate error results against it too. To keep
`tools/list` small, the result's schema is shallow: it describes two levels
of properties (the result's own, and those of its objects and arrays of
objects), and anything deeper is a bare `object` or `array`. The result
itself is always the full object, every level filled. The codes:

| `code` | When | What the agent should do |
| --- | --- | --- |
| `USAGE` | arguments valid by schema but wrong | fix the argument |
| `AUTH` | the token cannot be issued or is refused (401/403) | stop: the user must fix credentials or the permission level |
| `TIMEOUT` | the call ran out of time | call again, or wait for the order |
| `ORDER_FAILED` | an order ended failed; `details` has the order | read the order |
| `UNKNOWN` | unexpected; a write that may have been placed carries `details.idempotencyKey` | check the orders, or call again with the key |
| a refusal code | the platform refused: `NOT_FOUND`, `CONFLICT`, `PLAN_NOT_EXECUTABLE`, `PLAN_CHANGED`, or the platform's own code | as the hint says |

`--read-only` hides the seven tools that write and keeps 17: the 16 reads
and `emma_plan_check`, which saves nothing.

Ordering is two steps. `emma_plan_create` saves the plan and returns its
price and the platform's `projectionToken`; `emma_plan_order` needs that
token, so what is ordered is what was priced: a plan that changed since is
refused (`PLAN_CHANGED`, with the plan as it is now). A write whose outcome
is unknown (`UNKNOWN` with `details.idempotencyKey`) may have been placed:
check `emma_orders_list`, or call the tool again with that key, which the
order broker answers with the order it already placed instead of a second.

## Install from source

```sh
git clone https://github.com/emma-community/emma-mcp && cd emma-mcp
make emma-mcp                                  # ./emma-mcp, with the version stamped in
sudo install -m 0755 emma-mcp /usr/local/bin/  # or any directory on PATH
emma-mcp version
```

Requires Go 1.27 or later.

## Credentials

`emma-mcp stdio` acts either as **you**, signed in with `emma-mcp login`, or
as a **service app**. The first of these that applies wins, and the choice
is printed once on stderr when it starts:

1. `EMMA_CLIENT_ID` or `EMMA_CLIENT_SECRET` is set: the service app;
2. `--context` or `$EMMA_CONTEXT` names a context: its service app;
3. you are signed in to the contour: you;
4. the current context has a client id or secret: its service app (with
   `--contour`, only when it connects to that contour, by its `api-url` or
   `EMMA_API_URL` when set, else by its `contour`; otherwise `USAGE` names
   both);
5. otherwise you, not signed in: every tool call answers `AUTH` and says to
   run `emma-mcp login` (or to set the service-app variables).

### Signed in as yourself

```sh
emma-mcp login                  # the current context's (its API URL first), else prod
emma-mcp login --contour dev    # dev, staging or prod
emma-mcp login --no-browser     # print the portal sign-in URL instead of opening it
emma-mcp login --config ./cfg.yaml  # that file's current context gives the contour
emma-mcp logout --contour dev
```

`login` opens the sign-in page of the contour's portal, `/auth/signin` with the
sign-in request in `mcp_next` (`https://portal.emma.ms`, `https://portal.dev.emma.ms`,
`https://portal.staging.emma.ms`) in your browser, the same page the portal
itself signs you in with: email and password, Google, GitHub or Microsoft.
Once you are signed in there, the browser goes on to the emma sign-in of the
`emma-mcp-local` client and back to a loopback port (`127.0.0.1`, any free
port), where `login` waits up to 5 minutes. The loopback server answers only
`GET /callback` for `127.0.0.1:<port>`, and only once for this login's own
state; `--no-browser` prints the portal URL. `login` has no direct link to
the realm: it needs a portal that carries the request on after the sign-in,
and without one times out with nothing stored (the error says that the
portal may not pass `mcp_next` on yet). The browser must reach
`127.0.0.1:<port>` of the machine where `login` runs, so a login needs a
browser on that machine: over SSH or in a container it works only with a
forward of that port to the machine of your browser (the port is the one in
the `redirect_uri` inside the printed URL), and the file store below does not
change that. The tools then act with your own
platform role in your company, across all your projects: every tool that acts
in a project takes a `project` argument, and `emma_projects_list` lists your
projects. A login started while `stdio` runs is picked up by its next call,
without a restart.

- **Contour.** `--contour`, else the current CLI context's (of `--config`,
  else `$EMMA_CONFIG`, else `~/.emma/v3/config.yaml`): its API URL
  (`api-url`, or `EMMA_API_URL`) decides first when set, then its
  `contour`, else prod. With `--contour`, `login` and `logout` do not fail
  on a broken config file. `stdio` takes `--contour` too. A custom API URL
  has no contour: `login` and `logout` then ask for `--contour`, and it
  cannot be used signed in as yourself (`USAGE`): use its service app. An
  API URL of another contour than the login's is refused too (`USAGE`
  names it). Dev needs the VPN.
- **What is kept.** Only the refresh token of the sign-in, its session id
  and its DPoP key, in the system keychain: service `emma-mcp`, one entry
  per contour (the account is the issuer URL). Access tokens live in memory only. The portal
  keeps nothing of the sign-in for emma-mcp: it sees only the sign-in URL,
  and the code goes to the loopback port, where `login` exchanges it. macOS uses
  the login keychain; Linux needs a Secret Service (GNOME Keyring, KWallet)
  on D-Bus; Windows uses the Credential Manager. Only macOS has been run
  against a real keychain so far; CI runs on Linux with a fake one.
- **No keychain.** Where there is no system keychain to use (headless Linux,
  WSL, containers: no D-Bus session or no Secret Service on it; an entry
  too big for the platform's keychain), `emma-mcp login` keeps the
  sign-in in a file readable only by your user instead, as `gh` and
  `gcloud` do, and says so once on stderr: one file per contour in
  `~/Library/Application Support/emma-mcp/logins` on macOS,
  `$XDG_CONFIG_HOME/emma-mcp/logins` (default `~/.config/emma-mcp/logins`)
  on Linux, `%AppData%\emma-mcp\logins` on Windows. The file is not
  encrypted: the directory is `0700` and the file `0600`, readable by your
  user only (on Windows, through the access rights of your AppData). The
  file is for a machine with no keychain, not a way to sign in without a
  browser on it (see the loopback port above). While
  the file holds a sign-in it is the one used and refreshed; a later login
  that reaches the keychain removes it, and `emma-mcp logout` removes both.
  A desktop can hold both (a login while its keychain was out of reach, as
  over SSH with no D-Bus): `logout` and `login` revoke every readable
  sign-in of the contour, the file's and the keychain's, not only the one in
  use. A logout run where the keychain is not available removes the file
  only; the keychain sign-in stays live until a logout where the keychain
  answers.
  With neither a keychain nor a file, `stdio` says so on stderr and falls
  back to the service app of the context, if any. A keychain that is there
  but locked, gives no answer in 3 s or refuses is not "no keychain":
  `login`, `logout` and refreshes fail with its error as before, and
  nothing is written to the file.
- **Bound to a key.** Each `login` makes a new P-256 key and signs every
  request to the issuer (code exchange, refresh, revocation) with a DPoP
  proof of it (RFC 9449). The issuer binds the refresh token to that key, so
  Keycloak refuses the refresh token without the key: a token that leaks
  alone (a log, a dump, a copy of the token) is of no use. The key sits in
  the same keychain entry (or sign-in file), so this does not help against a
  process that can read the entry itself. The refresh token must be bound to
  the key (its `cnf.jkt` is the key's thumbprint); the access token may be a
  Bearer or a DPoP token, so a client that binds only refresh tokens works.
  `login` fails, and keeps nothing, when the issuer did not bind the refresh
  token to the login's key. Calls to the emma API stay Bearer, and serve and
  service-app mode send no proof. A sign-in kept by an earlier build (with
  no key) is unreadable: run `emma-mcp login` again.
- **Several processes** may share one sign-in: each refreshes it on its own
  and the last write wins. A refresh is saved only over the sign-in it
  refreshed, but the keychain has no compare-and-set: a logout or login in
  the same instant as a refresh can still be overwritten; the next call then
  answers `session expired or revoked`, and `emma-mcp login` fixes it.
  This needs the realm's `revoke_refresh_token` off
  (the default); with it on, a second process would end the first's
  sign-in.
- **Sign-out.** `emma-mcp logout` revokes the sign-in at the issuer and
  removes it; it is removed even when revoking fails or the issuer does not
  answer within 10 s. Calls to the issuer give up after 30 s. A new `login` revokes
  the sign-in it replaces. When the sign-in ends elsewhere (sign-out in the
  portal, an admin, the session limit), calls answer ``AUTH: session expired
  or revoked: run `emma-mcp login --contour …` ``.
- **Limits.** Calls count against your company's rate limit, shared with the
  portal. The list of your projects is read once per process and kept; a
  project created later is found after `emma_projects_list` is called again.
- **Older binaries** do not read the entry and keep working as a service app.
  An entry written by a newer emma-mcp is left as it is.
- The MCP specification says a stdio server should take its credentials from
  the environment rather than run an authorization flow; the browser sign-in
  is a deliberate exception, so that the tools act as the person using them.

### Service app

As a service app (one app = one project) emma-mcp uses the same
credentials as the [emma CLI v3](https://github.com/emma-community/emma-cli-v3).
It reads the CLI's config file and never writes it:

1. the context named by `--context`, else `$EMMA_CONTEXT`, else the current
   context of `~/.emma/v3/config.yaml` (or `--config`, or `$EMMA_CONFIG`);
2. then the environment, field by field: `EMMA_CLIENT_ID`,
   `EMMA_CLIENT_SECRET`, `EMMA_API_URL` (the gateway with its `/external`
   prefix, e.g. `https://api.dev.emma.ms/external`) and
   `EMMA_PROJECT_GROUP_ID`.

The easiest setup is to log in with the CLI (`emma auth login --contour dev
--client-id …`) and let emma-mcp use its current context. The SDK issues the
token and refreshes it; credentials never appear in tool arguments, results
or errors.

## Claude Code

```sh
claude mcp add emma -- emma-mcp stdio
# as yourself on dev (run emma-mcp login --contour dev first):
claude mcp add emma-dev-me -- emma-mcp stdio --contour dev
# a given CLI context, read-only:
claude mcp add emma-dev -- emma-mcp stdio --context dev --read-only
```

Then ask Claude "who am I on emma?": it calls `emma_whoami`; "what is the
cheapest VM?" calls `emma_cheapest`. The catalogue lookups that resolve
configurations, prices or combinations (`emma_product_get` with `shapes`,
`emma_product_template`, `emma_compute_types`, `emma_cheapest`,
`emma_provider_accounts`) need the MANAGE permission level, as in the CLI;
they save nothing.

"What did my last order do?" calls `emma_orders_list` and `emma_order_get`.
A long order is followed with `emma_order_wait`, called again while `done`
is false: one call waits at most 25 seconds, so that no client or proxy times it out.

To order, Claude builds a plan with `emma_product_template`, prices it with
`emma_plan_check`, saves it with `emma_plan_create` and, after you confirm
the price, orders it with `emma_plan_order`, which is paid. Run the server
with `--read-only` to keep it from writing anything.

## Remote mode

`emma-mcp serve` is a hosted server: Streamable HTTP (stateless, no
HTTP+SSE), an OAuth 2.1 resource server in front of the same tools. MCP
clients sign in at the portal's Keycloak (realm `emma`); every call acts as
that user, across their projects.

| Path | |
| --- | --- |
| `/mcp` (the path of `--resource-url`) | MCP endpoint; needs a bearer access token |
| `/.well-known/oauth-protected-resource` and `/.well-known/oauth-protected-resource/mcp` | protected-resource metadata (RFC 9728) |
| `/mcp/server-card` (the endpoint path plus `/server-card`) | MCP Server Card, no sign-in |
| `/healthz` | liveness, no sign-in |

The Server Card route is public: `GET` and `HEAD` answer the card from
`internal/discovery` as `application/mcp-server-card+json` with
`Access-Control-Allow-Origin: *`, `Cache-Control: public, max-age=3600` and
a strong `ETag` (`304` on a matching `If-None-Match`); `OPTIONS` answers a
CORS preflight with `204`; other methods get `405`. A build without a version
(`(devel)`) serves no card (`404`) and says so once in the log at start; the
rest of the server runs. Because the card carries the resource URL, a versioned `serve`
refuses a plain `http` resource URL unless its host is `localhost` or a
loopback address. Serve it over HTTPS in production (ext-server-card).

| Flag | Environment | |
| --- | --- | --- |
| `--listen` | `EMMA_MCP_LISTEN` | listen address, default `:8080` |
| `--resource-url` | `EMMA_MCP_RESOURCE_URL` | the endpoint's public URL, e.g. `https://mcp.example.com/mcp`; required |
| `--issuer-url` | `EMMA_MCP_ISSUER_URL` | the Keycloak realm, e.g. `https://…/realms/emma`; required |
| `--api-url` | `EMMA_API_URL` | the customer gateway: outside the cluster with its `/external` prefix (`https://api.dev.emma.ms/external`), inside it the bare service URL |
| `--contour` | `EMMA_MCP_CONTOUR` | `dev`, `staging` or `prod` when no API URL is set |
| `--read-only` | | hide every write tool, whatever the user's scopes |
| | `EMMA_MCP_EXCHANGE_CLIENT_ID` | token-exchange client, default `emma-mcp-server` |
| | `EMMA_MCP_EXCHANGE_CLIENT_SECRET` | its secret; required, environment only (from Vault) |

A flag wins over its variable. At start the server reads the issuer's OIDC
discovery (keys and token endpoint) and exits if it cannot. Logs are JSON on
stderr: one line per request (method, path, status, duration) and why a
token was refused; never a token, a header or a secret. SIGTERM stops
accepting requests and lets running ones finish (20 s).

**Tokens.** A request to `/mcp` needs `Authorization: Bearer <access
token>` signed by the issuer (JWKS from discovery), not expired (30 s
leeway on `exp` and `nbf`), whose `aud` holds the resource URL and whose
`scope` holds `mcp:read`. Anything else is 401 with
`WWW-Authenticate: Bearer error="invalid_token", resource_metadata="…",
scope="mcp:read"` (no `error` without a token); the portal's own tokens
(`aud` `ui`) are refused too. Every caller lists every tool;
without `mcp:write`, calling a write tool is 403 with
`error="insufficient_scope", scope="mcp:read mcp:write"`, so the client asks
the user for it (step-up). The
user's token never reaches the platform: the server exchanges it (RFC 8693
standard token exchange, same user, no extra audience) and caches the
platform token per user token (keyed by its SHA-256) until 30 s before it
expires.

**Projects.** Every tool that acts in a project takes a required `project`
argument, the project's global UUID; `emma_projects_list` lists the user's
projects, and `emma_whoami` says who the user is (company, user id, email,
scopes) without a project. An unknown project is `NOT_FOUND` with a hint to
call `emma_projects_list`. Locally (`stdio`) neither exists: the service
app fixes the project.

**Keycloak** (realm `emma`, set up by devops):

- `emma-mcp`: public client, standard flow with PKCE S256, redirect URI
  `http://localhost:33418/callback`, consent on; optional client scopes
  `mcp:read` (default) and `mcp:write`; two audience mappers putting the
  resource URL and `emma-mcp-server` into `aud`.
- `emma-mcp-server`: confidential client with standard token exchange on,
  and the claim mappers the gateway reads (`companyGlobalId`, `uid`,
  `email`, realm roles).

Run it locally against dev:

```sh
export EMMA_MCP_EXCHANGE_CLIENT_SECRET=…   # from Vault; never on the command line
emma-mcp serve --listen 127.0.0.1:8080 \
  --resource-url http://localhost:8080/mcp \
  --issuer-url https://<dev keycloak>/realms/emma --contour dev
```

Connect Claude Code and sign in (a browser opens; an existing portal
session is reused):

```sh
claude mcp add --transport http --client-id emma-mcp --callback-port 33418 \
  emma https://mcp.example.com/mcp
claude mcp login emma     # or /mcp in a session
```

## MCP Registry server.json

`emma-mcp registry-json` prints the `server.json` this build publishes to
the official MCP Registry (schema 2025-12-11), for the release workflow to
hand to `mcp-publisher`:

```sh
emma-mcp registry-json --resource-url https://emma-mcp.emma.ms/mcp > server.json
```

| Flag | Environment | |
| --- | --- | --- |
| `--resource-url` | `EMMA_MCP_RESOURCE_URL` | the public MCP endpoint, as `serve` takes it; required |

It holds the server name `ms.emma/mcp`, the title, a short description,
the website, the version of this build and one `streamable-http` remote at
the resource URL. The resource URL must be absolute `https` without query,
fragment or user info; plain `http` is accepted only for `localhost` and
loopback addresses (local runs; the Registry refuses private remotes
anyway). A build without a version (`(devel)`) refuses, so no document
carries a non-version: build with the version stamped in (`make emma-mcp`,
or a release).

The same source (`internal/discovery`) builds the MCP Server Card
(ext-server-card@28db12c, SEP-2127), which adds the protocol versions the
stateless handler serves over Streamable HTTP: 2026-07-28, 2025-11-25,
2025-06-18 and 2025-03-26 (2024-11-05 predates Streamable HTTP). A test
proves each handshake against the real handler, and both documents are
validated against their upstream schemas, vendored in
`internal/discovery/testdata`.

## Check with the MCP Inspector

```sh
make inspect     # npx @modelcontextprotocol/inspector --cli ./emma-mcp stdio --method tools/list
npx -y @modelcontextprotocol/inspector --cli ./emma-mcp stdio --method tools/call --tool-name emma_whoami
```

The Inspector starts the server with a minimal environment (and takes
`--config` for itself): pass variables with `-e`, for example
`--cli -e EMMA_CONTEXT=dev ./emma-mcp stdio …`. Inspector CLI 2.13 speaks
spec 2025-11-25; the server negotiates it.

## Development

```sh
make build vet lint test   # what CI runs, without coverage
make cover                 # tests with the 90% coverage gate
make snapshot              # every release target into dist/, nothing published
```

The CLI's config resolution (`internal/config`), error classification
(`internal/errclass`), plan-file templates (`internal/planfile`), lookups
(`internal/lookup`), product commands (`internal/product`) and the plan,
preset, instance and order commands with the order wait (`internal/state`)
are copied
from emma-cli-v3, not shared; their package docs name the CLI commit they
were copied from and what was left out. The fake gateway's fixtures
(`internal/testutil/testdata`) are the CLI's, recorded on dev.

## CI

CI and the release workflow fetch the SDK like any public module; they need
no secrets beyond the default `GITHUB_TOKEN`.

A tag `v*` builds the binaries for darwin, linux and windows (amd64, arm64)
and attaches them, with `checksums.txt` and SBOMs, to a GitHub pre-release in
this repository. Nothing is published anywhere else.

## License

MIT, see [LICENSE](LICENSE).
