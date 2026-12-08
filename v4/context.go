package apilogger

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// TaskInfo identifies one run of a scheduled task or job.
type TaskInfo struct {
	// Name of the task, e.g. "post-stay-medallia". Written as task.name.
	Name string

	// RunID is unique per run, so all logs of one execution can be grouped.
	// Written as task.run_id. Generated when empty.
	RunID string

	// StartTime of the run; logs carry the time elapsed since then as
	// duration. Set to now when zero.
	StartTime time.Time
}

// RequestInfo describes the HTTP (or gRPC) request being served. Middleware
// fills it from the incoming request; set it yourself with WithRequest for
// other transports.
type RequestInfo struct {
	// RequestID correlates logs of one request across services. Written as
	// http.request_id. Generated when empty.
	RequestID string

	// ClientIP is written as network.client.ip.
	ClientIP string

	// SessionID is written as session.id.
	SessionID string

	// APIKey is written masked (only the last 4 characters) as api_key.
	APIKey string

	// Method, Path, Route and UserAgent are written as http.method,
	// http.url_details.path, http.route and http.useragent. Route is the
	// route template, e.g. "/users/:id".
	Method    string
	Path      string
	Route     string
	UserAgent string

	// StartTime of the request; logs carry the time elapsed since then as
	// duration. Set to now when zero.
	StartTime time.Time
}

// MessageInfo describes the message being processed by a stream consumer
// (Kafka, SQS, Pub/Sub, ...). The attribute names match the messaging.* tags
// set on Datadog spans, so logs, traces and Data Streams Monitoring pathways
// for a topic can be filtered with the same facets.
type MessageInfo struct {
	// System is the messaging system, e.g. "kafka". Written as
	// messaging.system.
	System string

	// Destination is the topic or queue name. Written as
	// messaging.destination.
	Destination string

	// ConsumerGroup is written as messaging.consumer_group.
	ConsumerGroup string

	// Key and ID are the message key and id, written as
	// messaging.message_key and messaging.message_id when set.
	Key string
	ID  string

	// Partition and Offset are written as messaging.partition and
	// messaging.offset when System is "kafka".
	Partition int32
	Offset    int64

	// StartTime of the processing; logs carry the time elapsed since then as
	// duration. Set to now when zero.
	StartTime time.Time
}

type ctxKey struct{}

// logContext is immutable once stored in a context: every With* function
// stores a modified copy.
type logContext struct {
	task    *TaskInfo
	request *RequestInfo
	message *MessageInfo
	fields  []Field

	// statusCode is the response status, set only for the access log line
	// so it is written inside the same "http" object as the request.
	statusCode int
}

func fromContext(ctx context.Context) logContext {
	if ctx == nil {
		return logContext{}
	}
	lc, _ := ctx.Value(ctxKey{}).(logContext)
	return lc
}

func newID() string {
	if id, err := uuid.NewV7(); err == nil {
		return id.String()
	}
	return uuid.NewString()
}

// StartTask returns a context for a new run of the task called name, with a
// fresh run id and the start time set to now. Call it once at the beginning
// of each execution and pass the context to every log call.
func StartTask(ctx context.Context, name string) context.Context {
	return WithTask(ctx, TaskInfo{Name: name})
}

// WithTask returns a context carrying task. An empty RunID is generated and a
// zero StartTime is set to now.
func WithTask(ctx context.Context, task TaskInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if task.RunID == "" {
		task.RunID = newID()
	}
	if task.StartTime.IsZero() {
		task.StartTime = time.Now()
	}
	lc := fromContext(ctx)
	lc.task = &task
	return context.WithValue(ctx, ctxKey{}, lc)
}

// TaskFromContext returns the task stored by StartTask or WithTask.
func TaskFromContext(ctx context.Context) (TaskInfo, bool) {
	lc := fromContext(ctx)
	if lc.task == nil {
		return TaskInfo{}, false
	}
	return *lc.task, true
}

// WithRequest returns a context carrying req. An empty RequestID is generated
// and a zero StartTime is set to now. Middleware calls it for you.
func WithRequest(ctx context.Context, req RequestInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.RequestID == "" {
		req.RequestID = newID()
	}
	if req.StartTime.IsZero() {
		req.StartTime = time.Now()
	}
	lc := fromContext(ctx)
	lc.request = &req
	return context.WithValue(ctx, ctxKey{}, lc)
}

// RequestFromContext returns the request stored by WithRequest or Middleware.
func RequestFromContext(ctx context.Context) (RequestInfo, bool) {
	lc := fromContext(ctx)
	if lc.request == nil {
		return RequestInfo{}, false
	}
	return *lc.request, true
}

// RequestID returns the request id in ctx, or "" if there is none. Forward it
// to downstream calls (X-Request-ID header, Kafka header) to correlate them.
func RequestID(ctx context.Context) string {
	if req, ok := RequestFromContext(ctx); ok {
		return req.RequestID
	}
	return ""
}

// WithMessage returns a context carrying msg, for logs written while a
// consumed message is processed. A zero StartTime is set to now.
func WithMessage(ctx context.Context, msg MessageInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if msg.StartTime.IsZero() {
		msg.StartTime = time.Now()
	}
	lc := fromContext(ctx)
	lc.message = &msg
	return context.WithValue(ctx, ctxKey{}, lc)
}

// MessageFromContext returns the message stored by WithMessage.
func MessageFromContext(ctx context.Context) (MessageInfo, bool) {
	lc := fromContext(ctx)
	if lc.message == nil {
		return MessageInfo{}, false
	}
	return *lc.message, true
}

// withStatusCode returns a context whose logs carry the response status.
func withStatusCode(ctx context.Context, status int) context.Context {
	lc := fromContext(ctx)
	if lc.request == nil {
		return With(ctx, Group("http", Int("status_code", status)))
	}
	lc.statusCode = status
	return context.WithValue(ctx, ctxKey{}, lc)
}

// With returns a context whose logs also carry fields, e.g. a user or
// reservation id known for the rest of the request or task.
func With(ctx context.Context, fields ...Field) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(fields) == 0 {
		return ctx
	}
	lc := fromContext(ctx)
	merged := make([]Field, 0, len(lc.fields)+len(fields))
	merged = append(merged, lc.fields...)
	merged = append(merged, fields...)
	lc.fields = merged
	return context.WithValue(ctx, ctxKey{}, lc)
}

// attrs returns the attributes written for lc, in a stable order.
func (lc logContext) attrs() []slog.Attr {
	var attrs []slog.Attr

	if t := lc.task; t != nil {
		attrs = append(attrs, slog.Group("task",
			slog.String("name", t.Name),
			slog.String("run_id", t.RunID),
		))
	}

	if r := lc.request; r != nil {
		http := []any{slog.String("request_id", r.RequestID)}
		if r.Method != "" {
			http = append(http, slog.String("method", r.Method))
		}
		if r.Route != "" {
			http = append(http, slog.String("route", r.Route))
		}
		if r.Path != "" {
			http = append(http, slog.Group("url_details", slog.String("path", r.Path)))
		}
		if r.UserAgent != "" {
			http = append(http, slog.String("useragent", r.UserAgent))
		}
		if lc.statusCode != 0 {
			http = append(http, slog.Int("status_code", lc.statusCode))
		}
		attrs = append(attrs, slog.Group("http", http...))
		if r.ClientIP != "" {
			attrs = append(attrs, slog.Group("network", slog.Group("client", slog.String("ip", r.ClientIP))))
		}
		if r.SessionID != "" {
			attrs = append(attrs, slog.Group("session", slog.String("id", r.SessionID)))
		}
		if r.APIKey != "" {
			attrs = append(attrs, slog.String("api_key", MaskSecret(r.APIKey)))
		}
	}

	if m := lc.message; m != nil {
		var msg []any
		if m.System != "" {
			msg = append(msg, slog.String("system", m.System))
		}
		if m.Destination != "" {
			msg = append(msg, slog.String("destination", m.Destination))
		}
		if m.ConsumerGroup != "" {
			msg = append(msg, slog.String("consumer_group", m.ConsumerGroup))
		}
		if m.System == "kafka" {
			msg = append(msg, slog.Int64("partition", int64(m.Partition)), slog.Int64("offset", m.Offset))
		}
		if m.Key != "" {
			msg = append(msg, slog.String("message_key", m.Key))
		}
		if m.ID != "" {
			msg = append(msg, slog.String("message_id", m.ID))
		}
		if len(msg) > 0 {
			attrs = append(attrs, slog.Group("messaging", msg...))
		}
	}

	// duration is Datadog's standard attribute for elapsed time, in
	// nanoseconds. The most specific unit of work wins.
	var start time.Time
	switch {
	case lc.message != nil:
		start = lc.message.StartTime
	case lc.request != nil:
		start = lc.request.StartTime
	case lc.task != nil:
		start = lc.task.StartTime
	}
	if !start.IsZero() {
		attrs = append(attrs, slog.Int64("duration", time.Since(start).Nanoseconds()))
	}

	return append(attrs, lc.fields...)
}

// MaskSecret keeps only the last 4 characters of s, so a key can be told
// apart in logs without being exposed. Values of 8 characters or fewer are
// fully masked.
func MaskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return "****" + s[len(s)-4:]
}

// contextHandler adds the task, request, message and fields stored in the
// context to every record, including records written through Slog().
type contextHandler struct {
	next slog.Handler
}

func (h *contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if attrs := fromContext(ctx).attrs(); len(attrs) > 0 {
		r = r.Clone()
		r.AddAttrs(attrs...)
	}
	return h.next.Handle(ctx, r)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{next: h.next.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{next: h.next.WithGroup(name)}
}
