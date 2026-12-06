# One Billion Checkboxes

A live multiplayer grid of 32,768 × 32,768 = 1,073,741,824 checkboxes, served by one pure-Go
binary built on [Fletch](https://github.com/fletchhq/fletch) v0.3.0. Production runs at
[obc.wtz.nz](https://obc.wtz.nz) on a Vultr VPS (`linux/amd64`), deployed with Ship.

## Status

Milestones 1 to 3 are done: the engine and its memory-mapped file, the `obc.v1` WebSocket protocol
and fanout hub ([docs/protocol.md](docs/protocol.md)), and the browser client. Ops, the admin console,
and deployment come in milestone 4.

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
```

Settings are in `config/grid.yaml` (`GRID_PATH`, `GRID_SYNC_INTERVAL`, `GRID_LOCK_TIMEOUT`,
`GRID_AUDIT_INTERVAL`). `/healthz` and `/readyz` are built in; `/readyz` fails until the grid is mapped.

## Layout

```
main.go                 entry: bootstrap.App().Main(ctx)
bootstrap/              config, database, and module wiring
config/                 typed config and *.yaml (grid.yaml for the grid file)
modules/grid/           the product module: lifecycle, routes, page, grid command
modules/grid/engine/    bitset, pyramid, density, hotspots, sparks, auditor, mmap store
modules/grid/hub/       WebSocket fanout: shards, mailboxes, limits, stats
modules/grid/proto/     obc.v1 codec and golden vectors (testdata/proto)
resources/js/grid/      browser client: codec, net, cache, camera, renderers, HUD
ui/ resources/ public/  page shell, CSS, fonts, static files
database/               migrations (none yet)
storage/                grid.obc, app.db, backups/ (not in git)
tests/                  app tests, including exec-to-ready cold start
```

## Checks

```sh
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...
CGO_ENABLED=0 go test -race ./...
fletch check
```

Pure Go, `CGO_ENABLED=0`, no Node. The engine needs a unix host (Linux or macOS).

## License

Dual-licensed under [MIT](LICENSE-MIT) or [Apache-2.0](LICENSE-APACHE), at your option.
