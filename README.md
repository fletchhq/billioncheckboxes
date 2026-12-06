# One Billion Checkboxes

A live multiplayer grid of 32,768 × 32,768 = 1,073,741,824 checkboxes, served by one pure-Go
binary built on [Fletch](https://github.com/fletchhq/fletch) v0.3.0. Production runs at
[obc.wtz.nz](https://obc.wtz.nz) on a Vultr VPS (`linux/amd64`), deployed with Ship.

## Status

Milestone 1 (engine and persistence) is done: the bitset, its count pyramid, the memory-mapped grid
file, and the app shell. The WebSocket protocol and the canvas client come in milestones 2 and 3.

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
modules/grid/           the product module: lifecycle, page, grid command
modules/grid/engine/    bitset, pyramid, density, hotspots, sparks, auditor, mmap store
ui/ resources/ public/  page shell, CSS and JS, static files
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
