# Unitree log analytics — `robo.db` → dashboard

A Go server plus a single-page dashboard for exploring the Unitree robot-dog logs
that the ADBC robot writes into `assets/robo.db`.

It answers the questions you asked directly:

* **which log kinds exist and how often** → *Log levels* donut + the *Event timeline* +
  the *Component × level* heatmap
* **which error was the most common** → *Most frequent log lines* (messages are collapsed
  into templates first, see below) and the red *most common error* card
* **general visual exploration** → cross-filterable timeline, per-session table, and the
  telemetry that is hidden inside the JSON `fields` column

![dashboard](docs/screenshot.png)

## Quickstart

```bash
make run                       # → http://localhost:8080
make run DB=/path/to/other.db ADDR=:9000   # analyse a different dump

make test vet build            # tests, vet, single static binary in bin/logview
make dist                      # CGO-free linux/arm64 (the robot) + amd64 + darwin/arm64
make smoke                     # headless-browser test that clicks the real dashboard
```

`make smoke` needs `chromium-browser` and `node` (no npm packages). It starts the
server, opens the page in headless Chromium over the DevTools protocol, then
really clicks the level chips, types in the search box, selects a session, zooms
the timeline, opens the detail drawer, pages the table and downloads the
filtered CSV — 17 assertions about behaviour you would otherwise check by hand.

`go run ./cmd/logview -db assets/robo.db -addr :8080 -open` prints every endpoint it
serves and opens the browser. Flags: `-levels "0=trace,1=info,2=warn,3=error"` overrides
the level map, `-ro=false` allows a writable connection, `-open=false` skips the browser.

## What is actually in `robo.db`

678 rows in one table, `logs`, with `pushed` never set to 1 — **nothing in this file was
ever uploaded**, so the local file is the only copy.

| column | meaning |
| --- | --- |
| `id` | rowid |
| `device_id` | always `ubuntu` (the on-board PC) |
| `session_id` | 16 hex chars, one value per robot boot → 5 sessions |
| `wall_ms` | wall clock in ms since epoch (this is what the dashboard plots) |
| `mono_ns` | monotonic clock, ns since boot — **use for sub-run ordering, never across reboots** |
| `level` | numeric, see below |
| `component` | Go package of the logger: `FaceRecognizer`, `FollowPerson`, `Tracker`, `Follow`, `Control`, `Main`, `ObstacleMap`, `BallDetector` |
| `message` | formatted message (already interpolated — the variables are gone) |
| `fields` | JSON sidecar: `position`, `temperature`, `mode`, `progress`, `errorCode` |
| `pushed` | upload flag to the cloud; 0 for every row here |

**Wall clock spans 30.6 h** (08.12.2026 08:41:20 → 09.12.2026 15:15:09) while `mono_ns`
only spans **80 min** — the dog was booted five times and only ran in short bursts:

| session | started | events | errors | what happened |
| --- | --- | --- | --- | --- |
| `c27a945e…` | 08.12. 08:41:20 | 3 | 1 | boot died in `error in standup` after 2.7 s |
| `eeb65a65…` | 08.12. 08:41:55 | 3 | 1 | second boot, same failure after 1.2 s |
| `5e7b98b1…` | 08.12. 08:51:06 | 591 | 489 | the face-recognition error storm (485 of them) |
| `2c7cc025…` | 08.12. 09:11:01 | 59 | 0 | 24 min of clean ball following |
| `f1e5f93f…` | 09.12. 15:14:59 | 22 | 0 | 10 s of status + obstacle-map chatter |

### Log levels

Only three numeric levels appear, and the message text proves what they mean
(a row that reads `warning: height map transform not available…` is level 2, one that
reads `error in standup` is level 3, `mode: PASSIVE…` is level 1):

| raw level | name | entries | share |
| --- | --- | --- | --- |
| 1 | info | 186 | 27.4 % |
| 2 | warn | 1 | 0.1 % |
| 3 | error | 491 | 72.4 % |

There is **no `debug` in this dump** — the logger evidently runs with info as its floor,
so if you want debug lines you have to enable them on the robot, not in the viewer
(the viewer maps any level you declare via `-levels`, including `0=debug`).
The scheme is a hand-rolled 1/2/3 enum, not `slog`, `zap`, `zerolog` or syslog severity.

### The errors

* **485 × `face detection failed: OpenCV(4.10.0) /modules/dnn/src/in…: -1:-1:ErrorCode…`**
  = 71.5 % of *all* log lines and 98.8 % of all errors. They all come from **one session**
  (`5e7b98b1…`, 08.12. 08:51) at **2.36 errors per second for 3.4 min**: once the face
  model stops working the recognition loop spams the log until the run ends.
* **2 × `error in standup`** — and this is the interesting one: **2 of the 5 boots**
  (`c27a945e…`, `eeb65a65…`) consist of exactly three lines and die right there.
  Those are failed startups, not noise, and they are easy to miss because they are 2 rows
  out of 678.
* **1 × `warning: height map transform not available: failed to transform point (NaN, NaN, 0.000) …`**
  from `ObstacleMap` — odometry frame not ready while the obstacle map was already querying it.
* `FollowPerson` (75), `Tracker` (65) and `Follow` (29) entries are "ball lost",
  "waiting for a ball", "purse: lost the target" — **operational states that were logged at
  info level**, which is why the level distribution alone tells you nothing.

88 distinct message strings collapse into **35 templates**, 485 of the 678 lines are one
single template. Recommendation for the robot side: log these as a structured event with a
counter (`face_detect_fail count=…`) and rate-limit it, otherwise the useful 193 lines drown.

## Recommended stack (and why)

The frontend is **embedded into the Go binary**, so analysis is one file you can copy onto
the robot or into a container — no node_modules, no `go:embed` foot-guns, works offline in
the field.

| decision | choice | why | if it grows |
| --- | --- | --- | --- |
| language | **Go** | you asked for it, one static binary for linux/arm64, `database/sql` is all we need | — |
| SQLite driver | **`modernc.org/sqlite`** (pure Go) | `CGO_ENABLED=0` → cross-compiles for the ARM board with no sysroot; `mattn/go-sqlite3` needs cgo | switch to `mattn/go-sqlite3` if you need SQLite extensions or max write throughput |
| routing | **stdlib `net/http`** (Go 1.22 method patterns) | 8 endpoints, zero deps, middleware is 10 lines | `chi` when you need route groups/middleware; `gin`/`echo` if you want a JSON-framework feel |
| server | `http.Server` + `http.FileServerFS` + `embed.FS` | static + API from one process | `caddy`/`nginx` in front only if you expose it publicly |
| charts | **Apache ECharts** (vendored, ~1 MB) | canvas renderer stays smooth with 10⁵ points, has a real *time* axis with zoom/brush, stacked bars, heatmap; MIT-licensed | `uPlot` if you only plot numeric series (5–10× smaller), Vega-Lite if you want declarative specs |
| app code | **vanilla ES modules + DOM**, no build step | the whole dashboard is one 770-line file, reviewable without tooling | `htmx` + `templ` (still no JS build) or `Svelte`/`React` + Vite once you add routing/multiple pages |
| alternative architecture | **DuckDB-WASM + Arrow/IPC in the browser** | no backend at all, `SELECT` straight against a Parquet export, fastest to iterate on ad-hoc SQL | needs a WASM runtime in the browser and shipping the raw file |
| no-code option | **Grafana** (`sqlite` datasource) or **Metabase** | instant dashboards, alerting on `level=3` | multi-user server admin for a dev tool |

## How the data is displayed (the reasoning)

*Timeline first.* A log is a time series; every panel is a different projection of the same
filtered set. One shared filter object (`levels`, `components`, `sessions`, `q`, `from`,
`to`) drives all queries, and it is mirrored into the URL query string, so a filtered view
is a shareable link. Drag the timeline's range slider (or brush inside the chart) and that
window becomes the time filter for every other panel; double-click clears it.

| panel | question it answers |
| --- | --- |
| KPI cards | entries, error rate, sessions, entries/minute, how much is still unpulled |
| event timeline (stacked area by level) | *when* did it go wrong, and does an error storm hide everything else |
| log levels (donut) | level mix — the raw answer to "which kinds exist" |
| components (stacked bars) | which subsystem produces the noise |
| most frequent log lines (bars) | which *statement* fires most, after template normalisation |
| sessions (table) | boots: duration, error count, first line + worst error → failed startups jump out |
| component × level (heatmap) | where exactly noise and errors overlap |
| telemetry (auto) | numbers inside `fields` become time series; integer values also get a histogram; `position` becomes an x/y trace — **new fields appear without a code change** |
| log lines (table + drawer) | the raw lines, full `fields` JSON and monotonic timestamp per row |

**Message normalisation is the key trick.** `ball lost (5s, expected at 1.2m, 3.4m)` and
`ball lost (12s, expected at -0.4m, 1.1m)` are the same statement. `internal/store/template.go`
collapses numbers → `{n}`, ids → `{id}`, paths → `{path}`, times → `{time}`, quoted/other
strings → `{str}`, which turns 88 message strings into 35 templates and makes "most common
error" meaningful. (`{}` placeholders are only collapsed when the number is *not* preceded
by `(` or `,` at that depth, otherwise OpenCV's `(1:1008)` would silently turn into `({n}:{n})`.)

## API

| endpoint | purpose |
| --- | --- |
| `GET /api/health` | db path, `PRAGMA user_version`, row count |
| `GET /api/summary` | totals, level counts + names, components (+ per-level breakdown), sessions (+ per-session level map), top error, unpushed |
| `GET /api/timeline?bucket=60000` | counts per time bucket and level (`bucket` = ms, default auto ≈ 120 buckets) |
| `GET /api/templates?limit=25` | most frequent normalised messages (count, share, variants, sessions, first/last seen, example) |
| `GET /api/sessions` | per boot: window, duration, totals, level map, error rate, first line, worst error |
| `GET /api/logs?limit=50&offset=0&order=desc` | one page of raw rows + their template |
| `GET /api/metrics` | numeric / distributional / categorical fields and the x/y `position` trace |
| `GET /api/export?format=csv\|ndjson` | the current selection as a file |

Every endpoint takes the same filters: `level=3&level=2` (multi),
`component=Main,Follow`, `session=<id>`, `q=<text in message or fields>`,
`from=<ms>&to=<ms>`. Responses are gzip-compressed, `/api/*` sends
`Cache-Control: no-store`, errors are JSON `{status,error}`.

## Layout

```
Makefile                   run / build / test / smoke / dist / screenshot
cmd/logview/main.go        flags, graceful shutdown, browser launch
internal/store/            read-only SQL, level mapping, template normalisation
  store.go                 Open + all aggregate queries (pure SQL, testable)
  template.go              message → template
  level.go                 raw level → name
internal/httpapi/server.go JSON API + static serving + gzip + audit log
web/embed.go               go:embed of web/static
web/static/                index.html, app.js, style.css, vendor/echarts.min.js
scripts/smoke.mjs          headless Chromium test over the DevTools protocol
docs/screenshot.png        the dashboard, for this README
assets/robo.db             sample dump, opened read-only (678 rows, checkpointed)
```

## Development notes

* `go test ./...` runs against the real `assets/robo.db`: it asserts the normalisation
  behaviour (including the OpenCV-parenthesis guard), the level mapping, the KPI numbers
  (678 / 491 errors / 5 sessions), that the timeline buckets line up with the totals, that
  template counts sum to the filtered total, that filter params are OR-combined, that
  metrics extraction finds `position`/`temperature`, plus HTTP status codes and gzip.
* Every query is guarded by `PRAGMA query_only(1)`; `-ro` additionally opens the
  connection in SQLite read-only mode. WAL sidecars matter: a dump whose
  `robo.db-wal` still holds uncommitted rows loses them if you copy only the main
  file, so checkpoint before shipping (`sqlite3 robo.db "PRAGMA wal_checkpoint(TRUNCATE)"`).
  The sample dump here has been checkpointed — `robo.db-wal` is 0 bytes and all 678
  rows live in `robo.db`, so `assets/` is self-contained.
* Every request is logged as one line (`ts ip METHOD path -> status in dur`) — the tool
  doubles as a live tail of who is querying what.
* 14 Go tests (`go test ./...`) plus 17 browser assertions (`make smoke`,
  `scripts/smoke.mjs`). The browser script is the cheap way to keep the
  cross-filtering honest: it asserts the URL state survives a reload, that a
  timeline zoom becomes a time filter for every other panel, and that no
  uncaught exception is thrown while doing it.
* ECharts is vendored under Apache-2.0 (keep its license header in the file).
* Ideas: template IDs computed at ingest instead of at query time; `CREATE INDEX
  logs_wall/logs_level` for multi-million-row dumps; annotate sessions with the binary git
  hash; `POST` endpoint so the robot can push its own `pushed=0` backlog.
