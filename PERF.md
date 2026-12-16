# PERF — 2dph brain memory

Root cause + recipe for the 5.2GB RSS leak (2026-08-19). Source of truth:
`scripts/stack/serve-brain` and `scripts/docker-entrypoint` (same pattern, two places).

## Symptom

Running `serve.go` alone (single process):

- Every search loaded the 512MB embedding matrix in-process.
  `Close()` frees only the tokenizer, not the matrix.
- Spawned ~20 zombie `[serve]` subprocesses (`os.Executable` can't handle
  the `serve` subcommand).
- RSS grew to **5.2GB**.

## Fix (2 processes)

The embed daemon and the API must be separate processes:

1. `brain-search serve 17830` — loads the model **once**, keeps it resident
   (~1.1GB RSS), exposes `/embed`.
2. `brain-serve` — thin HTTP/MCP API (~100MB) that proxies embedding
   requests to the daemon.

Measured: daemon 1.1GB + API 100MB, zero zombies.

## Recipe

- Docker: the entrypoint already does this
  (`scripts/docker-entrypoint` `serve` branch starts `brain-search serve`
  before `brain-serve`).
- Bare host: `scripts/stack/serve-brain` — builds static binaries
  (`bin-build/brain-{serve,search,index}`) with Zig CGO, then starts both
  processes with reuse logic (curl health, keep running daemon/API).

## Search path reloaded the model per request (2026-09-23, #335)

Root cause + recipe for the second, larger leak. `internal/brain/search.go`
`embedQuery` (the no-daemon fallback) called `loadModel()` + `defer
model.Close()` on **every search**; `StaticModel.Close()` freed only the
tokenizer, not the safetensors matrix. So each request retained ~490 MB inuse
(~980 MB allocated: read buffer + matrix) until GC pressure caught up.

Measured live before (container `2dph-brain-1`, DB `kb.lbug` 11 MB):

- 13 sequential searches: RSS **147 MB → 6.8 GB**, swap 0 → 0.5 GB.
- pprof `alloc_space` total 16.98 GB, `loadMatrix` **13.84 GB (81.5%)**
  (`inuse_space` `loadMatrix` 488.6 MB).
- Long run: 13 GB (RSS 1.8 + swap 11.2) over 6 days.

Fix: the process-wide singleton cache from #110 was generalized
(`internal/brain/embedmodel.go`, formerly `ingestmodel.go`) and now backs
/ingest, the /search in-process fallback and ANN extract. `embedQuery` →
`embedInProcess()`; the shared model is never closed (`embedder` has no Close).
`StaticModel.Close()` now releases `mat` for the one-shot CLI tools. pprof is
pinned to loopback and the container has a 2 GiB memory limit
(`deploy.resources.limits.memory`).

Measured live after (same host, `KBSEARCH_NO_DAEMON=1`, `test/stress
--mix search:1 --c 1`): 49,448 sequential searches, 0 errors, p50 **6.0 ms**
(vs 1429 ms before), `alloc_space` `loadMatrix` **977 MB over the whole run =
exactly one load** (before: 13.84 GB over 13 requests). RSS: 143 MB cold →
1.68 GiB after warmup (shared model + 512 MiB pool + ANN), then 1.79 → 1.82
GiB over ~39k further searches (delta ~36 MiB, < 50 MiB); swap flat at
~4.5 MiB (before: 0.5 GiB after 13 requests). Container stays under the 2 GiB
limit. Tests: `internal/brain/embedmodel_test.go`.

## Buffer-pool leak (2026-08-20)

Sustained concurrent searches pinned the whole Ladybug FTS/vector buffer
pool: every `conn.Query`/`conn.Execute` result that was not closed kept its
C buffer pages pinned. After a load burst the pool was permanently full
(`Buffer manager exception: Unable to allocate memory! The buffer pool is
full and no memory could be freed!`) and **every** endpoint — even `/stats`
— returned 502 until a process restart.

Fixed in `internal/brain/*.go`: `defer res.Close()` on every QueryResult
(read + one-shot statements via `qClose`). Regression:
`TestConcurrentSearchesDontExhaustBufferPool` (red without the fix).
Live proof: `test/stress` at c=8/16 sustained now holds 0% errors.

## Memory profile / headroom (2026-12-16, #355)

Prod `2dph-brain-1` (2 GiB cgroup limit, 1416 leaves, model in-process) held
~1.82 GiB anon under 8w/32w read stress (no OOM, but thin headroom). Heap
profile explained it:

- Embedding matrix `loadMatrix` (`potion-multilingual-128m`): **488.6 MB**
  resident live. The loader allocated the file buffer (~488 MB) and the
  decoded matrix (~488 MB) at once — ~976 MB transient live, which pushed Go
  `HeapSys` to ~1.23 GB and anon RSS to ~1.82 GiB under GOGC=100.
- ANN snapshot `readSnapshot`: **63.6 MB** live, almost all of it
  `make(map[string]int, 1<<20)` preallocated for 1416 rows. After dropping the
  oversized hint it is **4.5 MB**.
- Ladybug buffer pool (`KB_BUFFER_POOL=512 MiB`) is lazy: only ~50 MB C RSS
  for the 22 MB DB; it is not the driver of the ~1.8 GiB anon.
- Rest is Go runtime/GC heap growth plus search allocations (the old ANN
  search retained every scanned candidate).

Fixes in the same change: stream-decode the safetensors matrix in 1 MiB
chunks (no double buffer), drop the 1M-entry ANN map hint, bounded top-k heap
in ANN search (no full candidate slice), and `GOMEMLIMIT=800MiB` in compose.

Isolated stand on a copy of the prod DB, 8w/32w × 30s, 0 errors:

| Config | Peak anon (8w / 32w) | Peak cgroup | p50 / p95 / p99 (32w) |
|---|---|---|---|
| baseline image | 1.81 / 1.82 GiB | 1.81 / 1.82 GiB | 267 / 349 / 390 ms |
| fixed, no limit | 1.60 / 1.61 GiB | 1.72 / 1.72 GiB | 269 / 359 / 391 ms |
| fixed + `GOMEMLIMIT=800MiB` | 1.37 / 1.37 GiB | 1.74 GiB | 244 / 334 / 367 ms |
| fixed + `GOMEMLIMIT=650MiB` | 1.23 / 1.24 GiB | 1.40 GiB | 266 / 361 / 406 ms |

`GOMEMLIMIT` is a soft limit: the Go runtime GCs earlier instead of growing
the heap; `650MiB` trades a little GC headroom for another ~130 MB anon.

## Tuning

- `KB_BUFFER_POOL` (bytes) sizes the Ladybug buffer pool. Compose caps it at
  512 MiB (was 4 GiB) — the served DB is ~11 MB, so a large pool only wastes
  memory. Rebuild (`--profile index`) uses its own larger pool. Smaller pools
  exhaust faster under concurrency; raise it only for hosts with a large DB.
- `KB_PPROF` (port) enables `net/http/pprof` on the API for
  cpu/heap/goroutine profiles (`go tool pprof`). It binds **127.0.0.1 only**
  (never the API host): leave it unset to disable.
- `GOMEMLIMIT` (Go runtime env, set in compose) caps the Go heap growth; see
  the profile above. It covers Go heap only — leave room for the C buffer
  pool under the container limit.
- `deploy.resources.limits.memory` (compose, brain) = 2 GiB hard ceiling so a
  memory regression is contained instead of eating host swap.

## Env

- `KBSEARCH_PORT` (default 17830) — embed daemon port.
- `KBSEARCH_NO_DAEMON=1` — force in-process embedding (only for testing).
- `KB_PORT` (default 8630), `KB_WORKERS` (API worker pool).