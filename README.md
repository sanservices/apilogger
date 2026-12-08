# apilogger

Shared Go logger for SAN services. One repository holds four major versions; each is its own Go module.

| Version | Import path | Use it for | Docs |
|---|---|---|---|
| **v4** (current) | `github.com/sanservices/apilogger/v4` | **New code: HTTP APIs, scheduled tasks and Kafka consumers.** JSON output for Datadog, trace correlation. Go 1.26.7+. | [v4/README.md](v4/README.md) |
| v3 | `github.com/sanservices/apilogger/v3` | Scheduled tasks only (task name, run uuid). Maintenance only. | [v3/README.md](v3/README.md) |
| v2 | `github.com/sanservices/apilogger/v2` | APIs only (request id, api key, client ip). Maintenance only. | [v2/README.md](v2/README.md) |
| v1 | `github.com/sanservices/apilogger` | Legacy. Do not use in new code. | [below](#v1-legacy) |

## Getting started with v4

```sh
go get github.com/sanservices/apilogger/v4
```

```go
logger := apilogger.New()    // JSON to stdout, level from LOG_LEVEL, dd.service/env/version from DD_*
apilogger.SetDefault(logger)

// Scheduled task: once per run.
ctx := apilogger.StartTask(ctx, "post-stay-medallia")

// HTTP API: once, around the router.
handler := apilogger.Middleware(apilogger.HTTPConfig{Logger: logger})(mux)

// Then, anywhere, with the context:
apilogger.Info(ctx, apilogger.LogCatRunningTask, "task running", apilogger.Status(apilogger.StatusCatPending))
apilogger.Error(ctx, apilogger.LogCatDatabase, "query failed", apilogger.Err(err))
```

```json
{"timestamp":"2026-12-04T10:00:03.1Z","level":"INFO","logger":{"method_name":"function.Handle","file":"function/handle.go:21"},"message":"task running","dd.service":"post-stay-medallia","category":{"code":"CJ001","type":"running_task"},"outcome":"Pending","task":{"name":"post-stay-medallia","run_id":"01a242fe-4ec1-725d-8bcb-2b3d57a2e573"},"duration":1200000}
```

See [v4/README.md](v4/README.md) for Kafka consumers, Datadog trace correlation, all options, and the migration table from v3.

## Repository layout

```
.          v1 module (github.com/sanservices/apilogger)
v2/        v2 module
v3/        v3 module
v4/        v4 module
.github/   CI: unit tests on PRs to master; draft release on v* tags
```

## Development

Each version is a separate module, so run commands inside its directory:

```sh
cd v4
go vet ./...
go test -race ./...
```

### Releasing

Versions are published with tags on the repository root. The tag's major number selects the directory (`v4.1.0` releases `v4/`, `v3.2.3` releases `v3/`):

```sh
git tag v4.0.0
git push origin v4.0.0
```

Pushing a `v*` tag creates a draft GitHub release.
Use semantic versioning: a breaking change to a published module needs a new major version directory, not a new tag on the old one.

## v1 (legacy)

```sh
go get github.com/sanservices/apilogger
```

v1 reads `api-key`, `x-request-id`, `remote-address` and `session` from the context once, when the logger is created:

```go
ctx := context.Background()

// The second argument is the path of a log file, or "" for stdout only.
logger := apilogger.New(ctx, "")

logger.Info(apilogger.LogCatDebug, "This is an info message")
logger.Warnf(apilogger.LogCatDebug, "This is a warning message with format, some number: %d", 100)
logger.ErrorWF(apilogger.LogCatDebug, &apilogger.Fields{"error": errors.New("my error message")})
```

Output:

```shell
INFO 2020/07/31 15:11:29 location="main.go:124", requestId="", clientIp="", apiKey="", sessionId="", ms="0.022536", function="apilogger.MyFunction", code="DBG01", type="debug", message="This is an info message"
WARN 2020/07/31 15:11:29 location="main.go:129", requestId="", clientIp="", apiKey="", sessionId="", ms="0.184334", function="apilogger.MyFunction", code="DBG01", type="debug", message="This is a warning message with format, some number: 100"
ERROR 2020/07/31 15:11:29 location="main.go:134", requestId="", clientIp="", apiKey="", sessionId="", ms="0.280195", function="apilogger.MyFunction", code="DBG01", type="debug", error="my error message"
```
