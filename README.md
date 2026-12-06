# One Billion Checkboxes

A 32,768 × 32,768 multiplayer grid (1,073,741,824 boxes) served from a single pure-Go binary
(`CGO_ENABLED=0`). It is an open-source showcase for
[Fletch](https://fletch.page), an all-Go full-stack web framework, and runs at
[obc.wtz.nz](https://obc.wtz.nz).

- **Off-heap grid.** One `MAP_SHARED` file (`grid.obc`): a 128 MiB bitset plus a 1.33 MiB count
  pyramid. The garbage collector never scans it; every toggle is lock-free and zero-allocation.
- **Binary WebSockets.** A 16-shard hub ticks at 20 Hz over `obc.v1`
  ([docs/protocol.md](docs/protocol.md)): dirty tiles are XOR-diffed, encoded once, and fanned out.
- **WebGL2 canvas** with a Canvas 2D fallback; vanilla ES modules, no npm, no Node.
- **Ops console** at `/admin` (Sight v0.3.0, Quiver, and Pulse v0.1.0), behind a password login.

Load run (`./app grid loadtest`, on an M5 Pro, 60 s, 6,020 viewers of which 1,020
hot and 20 abusive): 8,319 applied toggles/s, tick p50 2.33 ms and p99 3.61 ms, RSS 750 MiB,
HeapAlloc 413 MiB, GC pause p99 0.79 ms, zero dropped connections, and 0 drifted counters on the
audit after SIGTERM.

## How the grid works

- **Bitset.** 512 × 512 tiles of 64 × 64 boxes. Each `uint64` word is one 8 × 8 block, so a tile is
  64 words (512 B) and the whole world is 128 MiB.
- **Pyramid.** Per-tile counts (L6, 512²) up to L9 (64²) and the global checked count are stored as
  atomic counters (1.33 MiB). Finer densities (LOD 1–5) are counted from the bits on demand.
- **Toggles** are idempotent set-to-value writes (`atomic.Uint64.Or` / `.And`): a real flip changes
  every counter above it by exactly ±1; a repeat changes nothing.
- **Persistence.** `storage/grid.obc` (header, bits, counters) is mapped `MAP_SHARED`, so the grid
  lives in the page cache, not on the Go heap. A process crash loses nothing; a host crash loses at
  most the 5 s flush interval. A clean shutdown marks the file clean, so the next start maps it and is
  ready at once; after a crash the counters are rebuilt from the bits before the app reports ready.

## The client

Vanilla ES modules in `resources/js/` (no npm, no `package.json`), bundled by `fletch assets build`
(pure-Go esbuild) to about 19 KB gzipped.

- **Renderer.** One WebGL2 fragment shader draws every pixel from a bit atlas, a density atlas, and a
  page table, following Bloom's zoom ladder: density pixels when orbiting, 8 × 8 blocks, miniature
  squares, then full checkboxes with SDF edges and marks. A missing tile borrows the nearest coarser
  cached one. `resources/js/grid/render-2d.js` draws the same states with Canvas 2D; the page falls
  back to it when WebGL2 fails, and `?renderer=2d` forces it.
- **Network.** A join ticket from `/ws-ticket`, then `obc.v1`, with jittered backoff (0.5 s to 15 s, or
  the server's `retryAfterMs`), both viewports resent on reconnect, optimistic toggles reconciled by
  ACK, and an LRU of 1,024 LOD 0 and 1,024 density tiles.
- **Page.** `/` opens on the landing hero; `/@x,y[,z]` (z is log2 of CSS pixels per box) opens the
  canvas there, and the URL follows the camera. Strict nonce CSP, self-hosted fonts (OFL, licences in
  `docs/fonts/`), no inline styles.
- **Keys.** Arrows move the focus box (Shift 8, Alt 64), Space or Enter toggles it, `+` `-` `0` zoom
  and fit, `H` hotspot, `G` go to, `S` copy link, `T` theme, `?` help.

`tests/browser_test.go` runs the golden vectors through the JS codec in headless Chrome and drives
the built app with both renderers; it skips without Chrome. `OBC_SHOTS=dir` saves screenshots.

## Run it

```sh
fletch dev                  # or: CGO_ENABLED=0 go build -o app . && ./app
./app grid stats            # checked count and file state (works while the server runs)
./app grid audit            # check every counter against the bits
./app grid snapshot [file]  # gzip copy to storage/backups/ (works while the server runs)
./app grid restore <file>   # replace the grid file (server stopped)
./app grid loadtest         # idle, overview, hot, and abusive WebSocket clients
./app admin hash-password < pw.txt   # argon2id hash for ADMIN_PASSWORD_HASH
```

Settings are in `config/grid.yaml` (`GRID_PATH`, `GRID_SYNC_INTERVAL`, `GRID_LOCK_TIMEOUT`,
`GRID_AUDIT_INTERVAL`). `/healthz` and `/readyz` are built in; `/readyz` fails until the grid is mapped.

## Load shedding

Each IP gets 20 toggles/s (burst 40), each socket 10/s (burst 20), and the whole server 20,000/s.
Once a second a governor lowers the fanout tick from 20 Hz to 10 Hz, then 5 Hz, when a tick takes
over 25 ms or the process uses over 80% CPU, and climbs back after 10 s calm. Above
`GRID_SOFT_CONNS` (8,000) it stays at 10 Hz or below; at `GRID_MAX_CONNS` (15,000) `/ws-ticket`
answers 503 and the page falls back to polling `GET /v1/tile/{lod}/{tx}/{ty}` read-only.

## Ops console

`/admin` is a [Sight](https://github.com/fletchhq/sight) v0.3.0 panel with three parts:

- **Grid** (dashboard and page): boxes checked, viewers online, toggles a second, process RSS, Go
  heap, tick rate and p99; buttons for **Checkpoint**, **Audit pyramid**, **Freeze / Unfreeze**;
  clients by address prefix with **Kick**, a one-hour **Ban**, and **Exempt**; **Toggle limits**
  (per connection, per address, server-wide, each with a burst; 0 is no limit) applied live and
  kept in `grid_settings` in `storage/app.db`, with **Reset to defaults** back to
  `config/grid.yaml`; **God mode: exempt addresses** (an IPv4 address or IPv6 /64 or wider, plus
  **Exempt my address**). Every action is audited.
- **Jobs** (`sight/quiversight`): Quiver on SQLite in `storage/app.db`. Scheduled jobs:
  `grid.snapshot` hourly, `grid.og` (share image) every 5 min and once at boot, `pulse.prune` every
  6 h (keeps 7 days).
- **Pulse** (`pulse/pulsesight`): HTTP requests, runtime samples, and job runs, stored by
  `pulse/nock` in the same database.

The login form is at `/ops/login`. It is CSRF-protected and throttled per IP and per email.
Unauthenticated pages redirect there; panel Live and API requests get 401.

| Variable | Use |
| --- | --- |
| `ADMIN_EMAIL` | operator login (default `admin@obc.wtz.nz`) |
| `ADMIN_PASSWORD_HASH` | argon2id hash from `admin hash-password`; wins over `ADMIN_PASSWORD` |
| `ADMIN_PASSWORD` | plain password, 12+ characters in production; for local use |
| `ADMIN_SESSION_SECRET` | 32+ random bytes; signs the session and CSRF cookies |
| `ADMIN_HOST` | serve `/admin` only on this host, e.g. `ops.obc.wtz.nz` |
| `TRUSTED_PROXIES` | comma-separated CIDRs whose `X-Forwarded-*` headers are trusted |

In production the app refuses to start without a password or with a short session secret. In
development a missing password is replaced by a random one printed at boot.

## Deploy

Production is one Vultr VPS (`lax`, `vc2-2c-4gb`, Ubuntu 24.04, `linux/amd64`) deployed with
[Ship](https://github.com/watzon/ship) v0.8.0. Ship's config file is `ship.yml`; the RFC called it
`ship.toml`, but Ship v0.8.0 reads YAML only.

```sh
ship config production                  # resolved config, no network
ship provision apply production         # creates the server (billable)
ship secrets set production GRID_TICKET_SECRET   # and ADMIN_EMAIL, ADMIN_PASSWORD_HASH,
                                                 # ADMIN_SESSION_SECRET, STORAGE_SIGNING_KEY
ship deploy production
```

- The `Dockerfile` builds with `golang:1.27`, `CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, runs
  `fletch assets build`, and ships the binary on a distroless non-root image.
- The `obc-data` volume is mounted at `/app/storage` (`grid.obc`, `app.db`, `backups/`).
- The app listens on 8080 behind Ship's Caddy, which handles TLS and WebSockets for `obc.wtz.nz`.
  The firewall opens only 22, 80, and 443. Health check: `/readyz`.
- The grid file has one writer, so the service runs one replica and rolls stop-first
  (`max_surge: 0`, `max_unavailable: 1`).

## Layout

```
main.go                 entry: bootstrap.App().Main(ctx)
bootstrap/              config, database, Quiver, Pulse, and /admin wiring
config/                 typed config and *.yaml (grid.yaml for the grid file)
modules/grid/           the product module: lifecycle, routes, page, tile fallback, jobs, OG
                        image, the Sight Grid page, grid command
modules/grid/engine/    bitset, pyramid, density, hotspots, sparks, auditor, mmap store
modules/grid/hub/       WebSocket fanout: shards, mailboxes, limits, governor, bans, stats
modules/ops/            /ops/login: operator login, CSRF, throttle, admin hash-password
modules/grid/proto/     obc.v1 codec and golden vectors (testdata/proto)
resources/js/grid/      browser client: codec, net, cache, camera, renderers, HUD
ui/ resources/ public/  page shell, CSS, fonts, static files
database/               migrations (none yet)
storage/                grid.obc, app.db, backups/ (not in git)
tests/                  app tests: exec-to-ready cold start, admin wall, copy, browser
Dockerfile ship.yml     container image and Ship deploy config
```

## Checks

```sh
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...
CGO_ENABLED=0 go test -race ./...
golangci-lint run
fletch check
```

Pure Go, `CGO_ENABLED=0`, no Node. The engine needs a unix host (Linux or macOS).

## License

Dual-licensed under [MIT](LICENSE-MIT) or [Apache-2.0](LICENSE-APACHE), at your option.
