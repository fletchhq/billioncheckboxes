<!-- fletch:begin v0.3.0 -->
## Fletch

This app uses Fletch 0.3.0 (module `github.com/fletchhq/billioncheckboxes`). `fletch ax sync` writes this block; edit outside the markers.

### Layout

- `main.go` calls `bootstrap.App().Main(ctx)`; `bootstrap/app.go` loads `config/`, opens the Nock database, and mounts each module with `app.Mount(...)`
- `modules/<name>/`: one vertical slice with `module.go`, `routes.go`, `handlers.go`, `service.go`, `schema.go`, `schema_gen.go`, `store.go`, `views/`, `jobs.go`, `events.go`, `policy.go`, and tests
- `config/`: the typed config struct and `*.yaml` (`environments/<env>.yaml`, `storage.yaml`), encrypted `credentials.yaml.enc`
- `database/`: `migrations/` (SQL with `-- +fletch up|down`, `snapshot.json`), `seeders/`, optional shared `schema.go`
- `ui/`: shared UI: `ui/layouts/` page shells (`<slot:head>`, `<slot:scripts>`), `ui/components/` Crest primitives, `ui/partials/` app fragments such as the nav, `ui/emails/` Crest email templates (render with `mail.RenderHTML` from `mailer/`); domain views stay in `modules/<name>/views/`
- `commands/`: app commands (`commands_gen.go` is generated); `resources/`: CSS and JS; `public/`, `storage/`, `tests/`
- `fletch.plugins.go`: Crest plugins; `.fletch/`: local cache and `scaffold.json`, gitignored except `state-manifest.json`

### Conventions

- Pure Go: `CGO_ENABLED=0`, no Node.
- Every typed input has `Authorize(ctx) error` or embeds `fletch.Public`.
- Generated files (`_crest.go`, `_bind.go`, `schema_gen.go`, `commands_gen.go`) are committed. Run `fletch gen`; never edit them.
- Diagnostics share one shape (`code`, `severity`, `file`, `line`, `col`, `message`, `hint`, `fix`); every `--json` command reports failures as `{"error":{"code","message","hint"}}`.
- Before calling a change done: `fletch check --json` and `go test ./...`.

### Commands

- `fletch dev`: run with rebuild on save, CSS swap, an error overlay, and the dev dashboard
- `fletch build [--json]`: generate, build assets, and compile the app with `CGO_ENABLED=0`; `fletch mod sync`: point go.mod at a local Fletch checkout
- `fletch make module|handler|live|job|command|policy|migration|seeder <name>`: generate a module or one of its parts
- `fletch db generate <name>`: migration from the schema diff; `fletch db migrate|rollback|status|fresh|seed [--json]`: built-in migrator
- `fletch gen`: Crest, Nock `schema_gen.go`, binders, and command wiring; `fletch gen openapi` writes `openapi.json`
- `fletch check --json`: route, auth, template, asset, module-boundary, schema-drift, OpenAPI, and config checks
- `fletch config show|check|env-example`, `fletch credentials init|edit|show`: layered config and encrypted secrets
- `fletch storage ls|stat|put|get|rm|sign [--disk <name>]`: the configured storage disks
- `fletch jobs list|stats|retry|cancel|pause|resume`: the job queue
- `fletch assets build`: the production asset build into `public/dist/`
- `fletch <app command> [args]`: run an app command (built-in `serve`, `migrate`, `work`, `routes`, or one from `commands/`); `fletch app <command>` when it shares a name with a fletch command; `fletch help` lists them
- `fletch state plan [--fail-on-remount]`: what a deploy does to live sessions (see `multi-node` docs)
- `fletch island build <name>`: build a TinyGo island under `islands/` and check its size budget
- `fletch lsp`: the Crest language server for editors (wraps gopls); `fletch docs search "<query>"`: bundled docs for this version
- `fletch ax inspect [section] [--json]`: one of all, subsystems, routes, live, jobs, pubsub, storage, config, db_connections, modules, schema, openapi, assets, images, elements, commands; `fletch ax sync [--agents=claude,cursor,...]` rewrites these files

### Tools

Use the CLI form: it works the same in every client. The MCP tool of the same name is on server "fletch" (`.mcp.json`).

| CLI | MCP | Needs | Returns |
| --- | --- | --- | --- |
| `fletch inspect app_info --json` | app_info (MCP server "fletch") | static | Fletch and Go versions, module path, subsystem providers, route and component counts |
| `fletch inspect routes --json` | routes (MCP server "fletch") | static | Registered routes: method, pattern, name, input and output types |
| `fletch inspect url_for --json` | url_for (MCP server "fletch") | static | The URL of a named route from its parameters, host parameters included; absolute with base, a Host group, or a running fletch dev |
| `fletch inspect components --json` | components (MCP server "fletch") | static | Registered Live and static components; props: every Crest component in source with its exported props |
| `fletch inspect commands --json` | commands (MCP server "fletch") | static | The app's command line: built-in commands (serve, migrate, work, routes) and app commands, with flags; run one with fletch <name> |
| `fletch inspect live_state --json` | live_state (MCP server "fletch") | runtime | One Live session: fields (redacted), signals, seq, fingerprint |
| `fletch inspect schema --json` | schema (MCP server "fletch") | static | Tables, columns, foreign keys, and indexes declared in modules/*/schema.go and database/schema.go, with whether database/migrations/snapshot.json is in sync; live:true reads the dev database instead (needs fletch dev) |
| `fletch inspect db_connections --json` | db_connections (MCP server "fletch") | static | Database connections: driver, DSN with the password redacted, read replica, and pool stats (live with fletch dev) |
| `fletch inspect query --json` | query (MCP server "fletch") | runtime | Run SQL in a read-only transaction against the dev database (200 rows max) |
| `fletch inspect jobs --json` | jobs (MCP server "fletch") | runtime | Queued, running, and failed jobs, and schedules with their next run |
| `fletch inspect logs --json` | logs (MCP server "fletch") | runtime | The last N log lines of the dev app and the dev orchestrator; level keeps lines at or above it, since takes a duration (5m) or an RFC 3339 time |
| `fletch inspect browser_logs --json` | browser_logs (MCP server "fletch") | runtime | Browser console output, uncaught errors, and unhandled rejections from pages served by fletch dev |
| `fletch inspect last_error --json` | last_error (MCP server "fletch") | runtime | The last build or runtime error as a diagnostic |
| `fletch inspect check --json` | check (MCP server "fletch") | static | fletch check: route, auth, template, asset, module boundary, schema drift, OpenAPI, and config diagnostics |
| `fletch inspect state_plan --json` | state_plan (MCP server "fletch") | static | Per Live component: resume, rerender, or remount on deploy, against the state manifest |
| `fletch inspect docs_search --json` | docs_search (MCP server "fletch") | static | Search the bundled docs for this Fletch version |
| `fletch inspect record_rule --json` | record_rule (MCP server "fletch") | static | Record a project rule in .ai/rules/<slug>.md for the files its globs match, and rewrite .ai/rules/index.md |
| `fletch inspect ax_inspect --json` | ax_inspect (MCP server "fletch") | static | One section of fletch ax inspect, or all of them: subsystem providers, routes, Live pages, job kinds and schedules, pub/sub topics, storage disks, redacted config, asset pipeline, image presets, Crest elements, app commands, database connections, modules with their tables, routes, jobs, topics, and policies, the declared schema, and the OpenAPI document |

### Active setup

- Modules: `grid`, `ops`
- Subsystems: assets=assets.default, auth=auth.noauth, cache=cache.memory, images=images.local, mailer=mail.outbox, pubsub=pubsub.memory, quiver=quiver.sqlite, sessions=auth.dbsessions, storage=storage.signed
- Config environment: `development` (6 files)
- Storage disks: `local` (storage.signed, default)
- Job kinds: `grid.og`, `grid.snapshot`, `pulse.prune`
- Elements: `<f:icon>`
- Image presets: none
- App commands: `admin`, `grid`

### Skills

- `.agents/skills/alpine-and-assets/SKILL.md`: Use when changing CSS, Tailwind classes, JavaScript entry points, Alpine.js components, static files, or the Content-Security-Policy.
- `.agents/skills/config-and-credentials/SKILL.md`: Use when adding a setting, reading config, handling a secret, or changing an environment.
- `.agents/skills/crest-plugins/SKILL.md`: Use when adding, configuring, or writing a Crest element plugin (<f:icon>, <f:img>, <f:markdown>, or your own).
- `.agents/skills/data-and-migrations/SKILL.md`: Use when changing the database schema, writing migrations, querying data, or soft-deleting rows.
- `.agents/skills/hosting-and-domains/SKILL.md`: Use when serving several domains or tenant subdomains, adding customer custom domains, running behind a proxy, or signing users in across hosts.
- `.agents/skills/images-and-uploads/SKILL.md`: Use when showing images, adding image presets, or handling uploads.
- `.agents/skills/jobs-and-schedule/SKILL.md`: Use when adding background jobs, retries, or periodic schedules.
- `.agents/skills/live-components/SKILL.md`: Use when building or changing a Live page or component: a .crest view with its Go state, actions, and signals.
- `.agents/skills/modules/SKILL.md`: Use when adding a feature, a module, or code that crosses modules: routes, handlers, services, views, jobs, events, or policies.
- `.agents/skills/multi-node/SKILL.md`: Use when running Fletch on more than one node, choosing a pub/sub or session backend, or gating a deploy on Live state changes.
- `.agents/skills/pubsub-and-events/SKILL.md`: Use when publishing or handling domain events, fanning out to Live pages, or choosing a pub/sub backend.
- `.agents/skills/pulse/SKILL.md` (pulse): Use when wiring, configuring, or debugging github.com/fletchhq/pulse telemetry collectors, stores, or the pulsesight Sight plugin.
- `.agents/skills/routes-and-auth/SKILL.md`: Use when adding a route, a typed input, an authorization rule, sign-in, sessions, two-factor or passkey login, OAuth providers, or tokens.
- `.agents/skills/sight/SKILL.md` (sight): Use when building or changing a Sight back-office panel or plugin: resources, sections, fields, rich text, widgets, uploads, actions, dashboards, trash, impersonation, quiversight.
- `.agents/skills/storage/SKILL.md`: Use when storing files or uploads, adding a storage disk, or serving stored objects.
- `.agents/skills/testing/SKILL.md`: Use when writing or running tests for routes, Live pages, jobs, events, mail, or admin panels.
<!-- fletch:end -->

## One Billion Checkboxes

The design is the Architecture & Wire-Protocol RFC (Roost workspace `wsi_4145f543726c438993f50a1a3c29777d`).

- `modules/grid/engine` is pure Go and imports nothing from Fletch. It is unix-only (`mmap`, `flock`); Windows is not supported.
- The bits and the L6–L9/root counters live in the `MAP_SHARED` mapping of `storage/grid.obc`, off the Go heap. Never copy them onto the heap.
- `Grid.Set` is set-to-value and must stay at 0 allocs/op (`TestSetDoesNotAllocate`). Bit write first, then counters, then the dirty mark.
- No `Grid` call may run during or after `Store.Close`; the hub must stop its writers first.
- Checks: `CGO_ENABLED=0 go test -race ./...`, `fletch check`, `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...`. Fuzz: `go test -run '^$' -fuzz FuzzSet ./modules/grid/engine`. Benchmarks: `go test -run '^$' -bench . ./modules/grid/engine`.
