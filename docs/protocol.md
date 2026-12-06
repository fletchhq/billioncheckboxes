# obc.v1 wire protocol

obc.v1 is the binary WebSocket protocol between the One Billion Checkboxes server and its viewers. The Go codec is `modules/grid/proto`; `testdata/proto/*.json` holds golden vectors that every implementation must decode and encode byte for byte.

## The world

The grid is 32,768 × 32,768 boxes: 512 × 512 **base tiles** of 64 × 64 boxes. Box `(x, y)` lives in tile `(tx, ty) = (x >> 6, y >> 6)`. Inside a tile, each `u64` word holds one 8 × 8 block:

```
lx = x & 63, ly = y & 63
word    = (ly >> 3) * 8 + (lx >> 3)        0–63
bit     = (ly & 7) * 8 + (lx & 7)          0–63
wireBit = word << 6 | bit                  12 bits, the box's index in its tile on the wire
```

**Levels of detail.** LOD 0 is the boxes themselves. At LOD k (1–9) a **density tile** is 64 × 64 cells, row-major (`cell = row * 64 + col`), each covering 2^k × 2^k boxes; the world is `512 >> k` density tiles on a side. A cell's value is the count of checked boxes in it, `n` out of `cap = 4^k`, quantized to a byte:

- `q = 0` when `n = 0`
- `q = n` when `cap ≤ 255` (LOD 1–3 are exact)
- otherwise `q = max(1, ceil(n * 255 / cap))`, so a single checked box still shows

A **full** cell is `cap` at LOD 1–3 and 255 above.

## Transport

1. `GET /ws-ticket` returns `{"url": "/ws?expires=…&sig=…", "expires": "<RFC 3339>"}`: a signed join ticket, valid for 10 minutes. It is rate limited per client address (IPv4 address or IPv6 /64), 30 a minute by default.
2. Open a WebSocket on that URL with subprotocol `obc.v1`. The upgrade answers:
   - `403` without a valid, unexpired ticket
   - `429` over the per-address limits: 30 upgrades a minute, 8 open connections
   - `503` with `Retry-After` when the server is full or restarting
   - a cross-origin browser request is refused unless its origin is configured
3. Without the `obc.v1` subprotocol the server closes at once with `1008`.

Per-message compression is off. Client messages are binary; a text message closes with `1003`.

## Framing

Every integer is **little-endian**. Each WebSocket message is a batch of one or more frames:

```
frame := op u8 | flags u8 | len u16 | body[len]
```

`flags` bit 0 is URGENT: a hint the server sets on HELLO, ACK, PONG, and NOTICE. Clients ignore it on server frames and must send `flags = 0`; the other bits are reserved.

Limits: a client message is at most **256 bytes** and **16 frames** (**16 KiB** and **1024 frames** from an address the operator exempts); a server message is at most **256 KiB**. A client must skip server frames with an unknown op by their `len`; that is how later servers add frames compatibly.

## Client frames

| op | Name | len | Body |
| --- | --- | --- | --- |
| `0x10` | VIEWPORT | 10 | `slot u8, lod u8, x0 u16, y0 u16, x1 u16, y1 u16` |
| `0x11` | TOGGLE | 8 | `x u16, y u16, v u8, pad u8 = 0, cseq u16` |
| `0x12` | PING | 4 | `t u32` |
| `0x13` | RESYNC | 6 | `lod u8, pad u8 = 0, tx u16, ty u16` |

**VIEWPORT** sets what a slot shows: the inclusive rectangle `x0..x1 × y0..y1` of tiles at `lod`. Slot 0 is the main view (at most 192 tiles), slot 1 the minimap (at most 16). Every coordinate must be below `512 >> lod`. `x1 < x0` or `y1 < y0` clears the slot. A larger rectangle is shrunk around its center and answered with NOTICE `VIEWPORT_CAP`. The server sends a TILE for each tile that becomes subscribed and stops sending tiles that leave both slots. Twenty VIEWPORT and RESYNC frames a second are allowed; past that they are ignored with a NOTICE `RATE`, and a client that keeps going is closed with `1008`.

A client with slot 1 set also gets SPARKS.

**TOGGLE** sets box `(x, y)` to `v` (0 or 1). It is idempotent: setting a box to the value it has is a no-op. Each one gets an ACK with the same `cseq`.

**PING** is answered by a PONG echoing `t`. A connection that sends nothing for 45 seconds is closed; send a PING every 15 seconds when idle.

**RESYNC** asks for a fresh TILE of a subscribed tile; others are ignored.

## Server frames

| op | Name | Body |
| --- | --- | --- |
| `0x80` | HELLO (len 32) | `proto u8 = 1, flags u8, tileBits u8 = 6, worldBits u8 = 15, maxLod u8 = 9, tickHz u8, statsHz u8, pad u8, connId u32, toggleRate u16, toggleBurst u16, maxTilesMain u16, maxTilesMini u16, serverUnixMs u64, buildId u32` |
| `0x81` | TILE | `lod u8, enc u8, tx u16, ty u16, pad u16, seq u32` (12 bytes), then the payload of `enc` |
| `0x82` | DELTA | `lod u8, enc u8 = 0, tx u16, ty u16, n u16, seq u32`, then `n` entries |
| `0x83` | ACK (len 4) | `cseq u16, status u8, cur u8` |
| `0x84` | STATS (len 68) | `checked u32, clicksPerSec u32, viewers u32, peakViewers u32, heapAlloc u64, memTotal u64, rss u64, gcPauseP99Us u32, numGC u32, goroutines u32, uptimeS u32, tickP99Us u32, egressBps u32, cpuPermille u16, evictions u16` |
| `0x85` | HOTSPOTS | `n u8, pad u8, pad u16`, then `n ≤ 16` × `tx u16, ty u16, heatX16 u16, viewers u16` |
| `0x86` | SPARKS | `n u8, pad u8, pad u16`, then `n ≤ 32` × `x u16, y u16` |
| `0x87` | PONG (len 12) | `t u32, serverUnixMs u64` |
| `0x88` | NOTICE | `code u16, retryAfterMs u32, msgLen u8, utf8[msgLen]` |

HELLO is always the first frame. `toggleRate` and `toggleBurst` are the tightest toggle limit that applies to the connection when it opens, capped at 65535; `0` means no toggle limit applies, as for an exempt address. `seq` on TILE and DELTA is the server's tick number, for diagnostics and gap detection only.

**ACK status:** 0 APPLIED, 1 NOOP (the box already had that value), 2 RATE_LIMITED, 3 INVALID, 4 READ_ONLY (the server is shutting down or frozen). `cur` is the box's value now: authoritative, so a client reverts an optimistic toggle to it.

**NOTICE code:** 1 RESTARTING, 2 SHEDDING, 3 SLOW, 4 RATE, 5 VIEWPORT_CAP, 6 READ_ONLY. `retryAfterMs` is how long to wait before reconnecting, when it applies.

**STATS** comes once a second, followed by **HOTSPOTS**: the 16 hottest base tiles by a decaying change count (`heatX16` is changes per second × 16) and how many connections show each at LOD 0. `rss` includes the touched pages of the memory-mapped grid; `heapAlloc` and `memTotal` do not. `cpuPermille` is the process's share of all cores. `rss` is 0 where the OS does not report it.

**SPARKS** comes up to 5 times a second to minimap subscribers: boxes changed since the last one.

### TILE encodings

| enc | LOD 0 payload | LOD 1–9 payload |
| --- | --- | --- |
| 0 ZERO | none: every box clear | none: every cell 0 |
| 1 ONES | none: every box checked | none: every cell full |
| 2 RAW | 512 bytes: 64 × `u64` words in word order | 4,096 bytes: one `u8` per cell, row-major |
| 3 SPARSE | `n u16`, then `n` × `wireBit u16` of the checked boxes | `n u16`, then `n` × `cell u16, q u8` of the nonzero cells |
| 4 SPARSE_INV | `n u16`, then `n` × `wireBit u16` of the clear boxes | not used |

The server sends the smallest encoding; on a tie the lower `enc` wins.

### DELTA entries

- LOD 0: `n` × `u16` = `wireBit | value << 15`. Bits 12–14 are 0.
- LOD 1–9: `n` × `cell u16, q u8`.

Entries carry **absolute values**, not flips, so applying one twice, or a stale one before a fresh TILE, never corrupts state. For a changed tile the server sends a DELTA or a whole TILE, whichever is smaller (a tie goes to the DELTA).

## Delivery

- **Rates:** changed LOD 0 tiles are sent every tick (`tickHz` in HELLO, 20 by default, lowered under load). Density tiles at LOD 1–5 update 10 times a second and LOD 6–9 twice a second. A toggle normally reaches every viewer of its tile within two ticks.
- **Order:** frames for one connection arrive in the order the server produced them. A TILE for a new subscription is sent from the same state later DELTAs are computed against, so applying frames in order keeps a client exact.
- **Backpressure:** each connection has a 256 KiB send budget (4 MiB from an exempt address, which is also never closed for how often it starts lagging). When it is full the server drops that connection's frames for the affected tiles and, once the client catches up, sends those tiles whole. A connection that lags for over 10 seconds, starts lagging more than 3 times a minute, or has a write stalled for 5 seconds gets NOTICE `SLOW` and is closed with **1013**.
- **Restarts:** on shutdown the server sends NOTICE `RESTARTING` with a jittered `retryAfterMs` of 1–3 s and closes with **1001**. Reconnect with a new ticket, resend both VIEWPORTs, and fresh TILEs arrive.

## Limits

| Limit | Default |
| --- | --- |
| Toggles per connection | 10/s, burst 20 |
| Toggles per address (IPv4 or IPv6 /64) | 20/s, burst 40 |
| Toggles server-wide | 20,000/s, burst 20,000 |
| VIEWPORT and RESYNC per connection | 20/s |
| Open connections per address / server-wide | 8 / 15,000 |
| Upgrades and tickets per address | 30/min each |

Over a toggle limit the toggle is not applied: ACK `RATE_LIMITED` with the current value, and at most one NOTICE `RATE` a second.

The operator can change the three toggle limits at run time (0 turns a level off) and exempt address ranges from all three; both apply to open connections at once. HELLO is not resent, so an open connection keeps the numbers it was given. Exempt connections keep the VIEWPORT, connection, and upgrade limits, and a frozen grid still answers `READ_ONLY`.

## Close codes

| Code | When |
| --- | --- |
| 1001 | The server is restarting |
| 1003 | A text message |
| 1008 | A malformed message (see below), a missing subprotocol, or sustained VIEWPORT abuse |
| 1009 | A message over 256 bytes (16 KiB from an exempt address) |
| 1013 | Evicted as a slow consumer |

A client message is malformed, and closes the connection with 1008, when it is empty, has more than 16 frames (1024 from an exempt address), ends inside a frame header or body, sets a flag, uses an unknown or server op, has a body of the wrong length for its op, or has a field out of range (a coordinate outside the world or the LOD's tile grid, a slot above 1, a LOD above 9, a value above 1, a nonzero pad byte). The close reason names the class, such as `obc: field out of range`.

## Golden vectors

`testdata/proto/*.json` is generated by `go test ./modules/grid/proto -run TestGoldenVectors -update` and checked by the same test without the flag. Each file is `{"vectors": [...]}`, one vector per line:

```json
{"name": "toggle on", "hex": "110008000100020001000300", "frames": [{"op": "TOGGLE", "x": 1, "y": 2, "v": 1, "cseq": 3}]}
{"name": "x past the world", "hex": "110008000080000000000000", "error": "RANGE"}
```

- `client.json`: valid client messages. Decoding `hex` gives `frames`; encoding `frames` gives `hex`.
- `client_invalid.json`: messages a server must reject, with the error class: `EMPTY`, `TOO_MANY_FRAMES`, `TRUNCATED`, `FLAGS`, `UNKNOWN_OP`, `LENGTH`, `RANGE`.
- `tile.json`, `delta.json`, `control.json`: server messages. Frames describe meaning, not encoding: a LOD 0 TILE lists its checked boxes as `set` (wireBits, ascending) and a density TILE its nonzero cells as `cells` (`[cell, q]`), whatever `enc` was used. DELTA `entries` are `[wireBit, value]` at LOD 0 and `[cell, q]` above. A frame with an unknown op is skipped, so it does not appear in `frames`.

A breaking change to any of this is a new subprotocol, `obc.v2`.
