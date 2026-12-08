# apilogger v4

Structured logger for SAN services. It works for **HTTP APIs**, **scheduled tasks** (cron jobs, Knative functions) and **stream consumers** (Kafka).
It writes one JSON object per line using Datadog's standard attribute names, so logs are parsed without a custom pipeline and can be correlated with traces.

Requires Go 1.26.7 or newer. Its only runtime dependency is `github.com/google/uuid`.

```sh
go get github.com/sanservices/apilogger/v4
```

## Quick start

```go
logger := apilogger.New()   // JSON to stdout; level from LOG_LEVEL; dd.service/env/version from DD_SERVICE/DD_ENV/DD_VERSION
apilogger.SetDefault(logger) // package-level functions, slog and the standard log package now go through it
```

Every log call takes a `context.Context`, a log category and a message, plus optional fields:

```go
apilogger.Info(ctx, apilogger.LogCatRepoOutput, "profile loaded", apilogger.String("account", acc))
apilogger.Error(ctx, apilogger.LogCatDatabase, "query failed", apilogger.Err(err))
apilogger.Warnf(ctx, apilogger.LogCatCacheRead, "cache miss for %s", key)
```

Data shared by a whole task, request or message (task name, request id, client ip, topic, ...) is stored once in the context.
Every line logged with that context includes it.

## Scheduled tasks

```go
func Handle(w http.ResponseWriter, r *http.Request) {
	ctx := apilogger.StartTask(r.Context(), "post-stay-medallia") // new run id, start time = now

	apilogger.Info(ctx, apilogger.LogCatRunningTask, "task running",
		apilogger.Status(apilogger.StatusCatPending), apilogger.Step("001"))

	if err := run(ctx); err != nil {
		apilogger.Error(ctx, apilogger.LogCatRunningTask, "task failed",
			apilogger.Status(apilogger.StatusCatFailed), apilogger.Step("001"), apilogger.Err(err))
		return
	}
	apilogger.Info(ctx, apilogger.LogCatRunningTask, "task finished",
		apilogger.Status(apilogger.StatusCatPassed), apilogger.Step("001"))
}
```

```json
{"timestamp":"2026-12-04T10:00:03.1Z","level":"INFO","logger":{"method_name":"function.Handle","file":"function/handle.go:21"},"message":"task finished","dd.service":"post-stay-medallia","category":{"code":"CJ001","type":"running_task"},"outcome":"Passed","step":"001","task":{"name":"post-stay-medallia","run_id":"01a242fe-4ec1-725d-8bcb-2b3d57a2e573"},"duration":3104558000}
```

`duration` is in nanoseconds since the run started, which is Datadog's standard unit.

## HTTP APIs

`Middleware` is plain `net/http` middleware, so it works with `http.ServeMux` and any router that accepts `func(http.Handler) http.Handler`:

```go
mux := http.NewServeMux()
mux.HandleFunc("GET /users/{id}", getUser)

handler := apilogger.Middleware(apilogger.HTTPConfig{
	Logger:  logger,
	Skipper: func(r *http.Request) bool { return r.URL.Path == "/health" },
})(mux)

http.ListenAndServe(":8080", handler)
```

For each request it:

- reads `X-Request-ID` (or generates one) and returns it in the response header;
- reads the client ip (`X-Forwarded-For`, `X-Real-IP`, then the connection), `Session` and `Api-Key` (written masked as `****1234`);
- stores all of that in the request context, so handler logs include it;
- writes one access log line when the request finishes: `INFO` for 1xx–3xx, `WARN` for 4xx, `ERROR` for 5xx.

Header names and proxy handling can be changed in `HTTPConfig`.
To get the same behavior in a gRPC interceptor or another framework, call `cfg.RequestInfo(r)`, `apilogger.WithRequest(ctx, info)` and `cfg.LogRequest(ctx, status, err)` yourself.

Pass `apilogger.RequestID(ctx)` to downstream calls (HTTP header, Kafka header) so their logs share the id.

## Kafka and other stream consumers

```go
ctx := apilogger.WithMessage(ctx, apilogger.MessageInfo{
	System:        "kafka",
	Destination:   msg.Topic,
	ConsumerGroup: "loyalty-consumer",
	Partition:     msg.Partition,
	Offset:        msg.Offset,
	Key:           string(msg.Key),
})
apilogger.Info(ctx, apilogger.LogCatKafkaProcessMessage, "message processed")
```

Lines get `messaging.system`, `messaging.destination`, `messaging.consumer_group`, `messaging.partition`, `messaging.offset` and `messaging.message_key`.
These match the `messaging.*` tags on Datadog spans, so logs can be filtered with the same facets as traces and Data Streams Monitoring for that topic.
To keep a request id across the topic, put `apilogger.RequestID(ctx)` in a message header when producing.
When consuming, read it back into `apilogger.WithRequest(ctx, apilogger.RequestInfo{RequestID: id})`.

## Datadog

| Attribute | Content |
|---|---|
| `timestamp`, `level`, `message` | Recognized by Datadog's default remappers. `level` is `DEBUG`, `INFO`, `WARN`, `ERROR` or `FATAL`. |
| `dd.service`, `dd.env`, `dd.version` | From `DD_SERVICE`, `DD_ENV`, `DD_VERSION` or the `WithService`/`WithEnv`/`WithVersion` options. |
| `dd.trace_id`, `dd.span_id` | Added when a Datadog span is in the context (see below). |
| `logger.method_name`, `logger.file` | Function and `dir/file.go:line` of the log call. |
| `category.code`, `category.type` | The log category (`LogCat`). |
| `outcome`, `step` | Step status and step id. |
| `error.kind`, `error.message` | From `apilogger.Err(err)`. Used by Error Tracking. |
| `duration` | Nanoseconds since the task, request or message started. |
| `task.*`, `http.*`, `network.client.ip`, `session.id`, `api_key`, `messaging.*` | From the context. |

The step status is written as `outcome`, not `status`, because Datadog uses `status` for the log level.
If a step status were written as `status`, an error line with `"status":"Failed"` would not be shown as an error.

**Trace correlation.** Log with the context that holds the span; that is the only requirement.

- Services built with **Orchestrion** get `dd.trace_id`/`dd.span_id` automatically, because Orchestrion instruments `slog.New`, which `apilogger.New` uses. Do not add a wrapper.
- Services that use dd-trace-go **without Orchestrion** add the wrapper:

  ```go
  import slogtrace "github.com/DataDog/dd-trace-go/contrib/log/slog/v2"

  logger := apilogger.New(apilogger.WithHandlerWrapper(slogtrace.WrapHandler))
  ```

Put the Datadog HTTP tracing middleware outside `apilogger.Middleware` so the access log line also has the trace id.

## Other options

```go
apilogger.New(
	apilogger.WithLevel(apilogger.LevelDebug), // or a *slog.LevelVar to change it at runtime
	apilogger.WithFormat(apilogger.FormatText), // key=value lines for local development
	apilogger.WithOutput(file),
	apilogger.WithoutSource(),                  // skip logger.method_name/logger.file
)
```

- `logger.Slog()` returns a `*slog.Logger` for libraries that accept one.
- `logger.StdLogger(level)` returns a `*log.Logger` for libraries that need that type (e.g. `http.Server.ErrorLog`).
- `apilogger.With(ctx, fields...)` adds fields to every later line logged with that context, e.g. a user id once it is known.

## Migrating from v3

| v3 | v4 |
|---|---|
| `apilogger.New()` also set the global logger | `apilogger.New()` + `apilogger.SetDefault(l)`; package functions work without it |
| `apilogger.NewContextLogger(ctx, name)` or a hand-written `SetLoggerConfig` | `apilogger.StartTask(ctx, name)` |
| `l.Info(ctx, cat, status, "msg")` | `l.Info(ctx, cat, "msg", apilogger.Status(status))` |
| `l.InfoWF(ctx, cat, status, &apilogger.Fields{"message": "m", "step": "002"})` | `l.Info(ctx, cat, "m", apilogger.Status(status), apilogger.Step("002"))` |
| `&apilogger.Fields{"error": err}` | `apilogger.Err(err)` |
| `"duration": time.Since(start).Seconds()` | not needed: `duration` is automatic |
| text `INFO 2024/09/23 uuid="..", taskName=".."` | JSON; `task.run_id`, `task.name` |
| errors to stderr, info to stdout | everything to stdout (one ordered stream) |

The log categories and their codes are the same as in v3.
v4 adds `LogCatShutdown` (STT002), `LogCatHTTPRequest` (REQ005) and `LogCatHTTPClient` (EXT002), plus `StatusCatSkipped`.
