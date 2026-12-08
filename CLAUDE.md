# CLAUDE.md

Shared Go logger used by many SAN services (about 60 import v3, about 70 import v2). Changes here ship to all of them, so be conservative with anything already published.

## Layout

Four independent Go modules in one repo. Always `cd` into the module before running Go commands.

| Dir | Module | Status |
|---|---|---|
| `.` | `github.com/sanservices/apilogger` (v1, go 1.14) | Frozen. Do not change. |
| `v2/` | `.../apilogger/v2` (go 1.15) | Maintenance only. APIs. |
| `v3/` | `.../apilogger/v3` (go 1.15) | Maintenance only. Scheduled tasks. `TestFuncName` fails on master (known, caller-depth bug). |
| `v4/` | `.../apilogger/v4` (go 1.26.7) | Current. APIs, scheduled tasks and Kafka consumers. Do new work here. |

New features go in v4. In v1-v3, only fix bugs, and never change an exported signature or the output format: services parse those lines.

## Commands (v4)

```sh
cd v4
gofmt -l .            # must print nothing
go vet ./...
go test -race ./...   # run with -race: the logger is used concurrently by APIs
```

CI (`.github/workflows/unit_testing.yml`) runs `go test` only on the root v1 module, so it does not test v2-v4. Run v4's tests locally before pushing.

## v4 design

- Built on `log/slog`. `New` builds a JSON (or text) handler, wraps it in `contextHandler`, then calls `slog.New`. Keep the `slog.New` call: Orchestrion instruments it to add `dd.trace_id`/`dd.span_id`. Without Orchestrion, users pass `WithHandlerWrapper(slogtrace.WrapHandler)`.
- No Datadog dependency in the module. Trace correlation works only because the log call passes `ctx` through to `Handler.Handle`. Never drop or replace the caller's context.
- Context data lives in one immutable `logContext` value under an unexported key (`context.go`). `StartTask`, `WithTask`, `WithRequest`, `WithMessage` and `With` copy it; never mutate a stored one.
- `contextHandler.Handle` adds the context attributes, so plain slog calls through `Logger.Slog()` are enriched too.
- `Middleware` (`middleware.go`) is plain `net/http`. The services do not use Echo; do not add framework dependencies. `HTTPConfig.RequestInfo` and `HTTPConfig.LogRequest` are exported so other transports (such as gRPC interceptors) can reuse them.

## Rules that are easy to break

- **Caller location.** `callerSkip = 3` in `logger.go` assumes every public function or method calls `Logger.log` directly. Do not add an intermediate helper between a public entry point and `log`; `TestCallerLocation` catches it.
- **Datadog attribute names.** Output keys follow Datadog's standard attributes: `timestamp`, `level`, `message`, `error.kind`/`error.message`, `duration` (nanoseconds), `http.request_id`, `http.status_code`, `network.client.ip`, `dd.service`/`dd.env`/`dd.version`. Do not rename them.
- **Never emit a top-level `status` key.** Datadog uses it as the log level. Step outcome is `outcome` (`Status()` field).
- **No duplicate JSON keys.** Request data and the access-log status code share one `http` object. That is why `statusCode` is stored on `logContext` and not passed as a separate `http` group. Do the same for any new attribute under `http`, `task`, `messaging`, `network` or `error`.
- **Secrets.** API keys are logged only through `MaskSecret` (last 4 characters). Never log raw credentials, tokens or full request bodies.
- **Log categories.** Codes must be unique and stable, because dashboards filter on them. Add new `LogCat` values to the `allLogCats` slice too, so `TestLogCategories` checks them. Never reuse or change an existing code.

## Releasing

Tags on the repo root select the module by major version: `v4.x.y` releases `v4/`. A breaking change to a published module needs a new major directory (`v5/`), not a tag on the old one. Pushing a `v*` tag creates a draft GitHub release.

## Docs

User-facing docs: `README.md` (overview and version choice) and `v4/README.md` (full v4 usage and v3 migration table). Update `v4/README.md` whenever v4's API or output changes.
