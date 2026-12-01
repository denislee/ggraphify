# globalquery — a shared in-memory global graph

`graphify query` on the 340 MB global graph takes ~18 s per call, because every
invocation re-reads and re-warms the whole file. `ggserve` loads the graph
**once** into a long-running local process and answers queries against that one
copy over HTTP, so a query is fast after the first load. Hits are rewritten to
openable `~/git/<repo>/<file>` paths.

## Install

```bash
tools/globalquery/install.sh   # copies ggserve.py to ~/.local/share/ggraphify/globalquery/,
                               # ggq to ~/.local/bin/, enables + (re)starts the user unit
ggq health                     # "ready": true after the first load (~30 s)
```

Re-run it after changing `ggserve.py` or `ggq`.

## Usage

```bash
ggq query "how does the deploy pipeline work" --budget 3000 --depth 3
ggq path "AlphaService" "ZetaClient"
ggq explain "ZetaClient"
ggq health
```

`ggq` talks to `http://127.0.0.1:7791` (override with `GGQ_PORT`, timeout with
`GGQ_TIMEOUT`). If the service is not running it prints the `systemctl` command
to start it and exits 2. While the service answers 503 — the first load, or a
reload — `ggq` says so once on stderr and retries every `GGQ_WAIT_STEP` seconds
(3) for up to `GGQ_WAIT` seconds (90), then exits 1.
`tools/globalquery/test_ggq.sh` tests that against a stub server.

## How it works

* `ggserve.py` loads `~/.graphify/global-graph.json` (override with `--graph`)
  and `~/.graphify/global-manifest.json` (`--manifest`).
* A background thread reloads the graph when the file changes (`--poll`,
  `--settle`). It releases the old copy *before* parsing the new one, so two
  never coexist in memory: queries answer 503 for the length of a reload
  (about 20 s on the full graph), as they do until the first load finishes.
  The HTTP server is available immediately. A load that fails is retried
  with exponential backoff while the file is unchanged, and at once when it
  changes. A file past graphify's size cap (`GRAPHIFY_MAX_GRAPH_BYTES`,
  512 MiB by default) is refused *before* the old copy is released, so the
  service keeps answering from the graph it has.
* `/health`, `/query`, `/path` and `/explain` are the routes; every graph call
  is serialised with a lock because graphify builds lazy caches on the graph.
* Node `source_file` values are rewritten using each repo's `.graphify_root`
  (from the manifest) into `~/git/<repo>/...`; repos without a root fall back to
  `<repo>:<file>`.
