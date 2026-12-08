package apilogger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestLogger returns a JSON logger writing to a buffer, with no Datadog
// tags so tests do not depend on the environment.
func newTestLogger(t *testing.T, opts ...Option) (*Logger, *bytes.Buffer) {
	t.Helper()
	buf := &bytes.Buffer{}
	base := []Option{WithOutput(buf), WithLevel(LevelDebug), WithService(""), WithEnv(""), WithVersion("")}
	return New(append(base, opts...)...), buf
}

// lines decodes every JSON line written to buf.
func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		out = append(out, m)
	}
	return out
}

func lastLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	all := lines(t, buf)
	require.NotEmpty(t, all)
	return all[len(all)-1]
}

// get reads a nested key such as "task.name".
func get(m map[string]any, path string) any {
	var cur any = m
	for _, k := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[k]
	}
	return cur
}

func thisLine() string {
	_, file, line, _ := runtime.Caller(1)
	return fmt.Sprintf("%s:%d", shortFile(file), line)
}

func TestDatadogAttributeNames(t *testing.T) {
	l, buf := newTestLogger(t)

	l.Info(context.Background(), LogCatStartUp, "service started", Status(StatusCatPassed), Step("001"))

	m := lastLine(t, buf)
	assert.Equal(t, "INFO", m["level"])
	assert.Equal(t, "service started", m["message"])
	assert.NotEmpty(t, m["timestamp"])
	assert.Equal(t, "STT001", get(m, "category.code"))
	assert.Equal(t, "service_startup", get(m, "category.type"))
	assert.Equal(t, "Passed", m["outcome"])
	assert.Equal(t, "001", m["step"])

	// "status" is Datadog's log level attribute; the step outcome must not
	// overwrite it. slog's own key names must not leak either.
	for _, k := range []string{"status", "msg", "time", "source"} {
		assert.NotContains(t, m, k)
	}
}

func TestCallerLocation(t *testing.T) {
	ctx := context.Background()
	l, buf := newTestLogger(t)
	SetDefault(l)
	t.Cleanup(func() { defaultLogger.Store(nil) })

	// Every entry point must report this file and line, not apilogger's.
	cases := []struct {
		name string
		call func() string
	}{
		{"method", func() string { l.Info(ctx, LogCatDebug, "x"); return thisLine() }},
		{"method f", func() string { l.Warnf(ctx, LogCatDebug, "%d", 1); return thisLine() }},
		{"package", func() string { Error(ctx, LogCatDebug, "x"); return thisLine() }},
		{"package f", func() string { Debugf(ctx, LogCatDebug, "%d", 1); return thisLine() }},
		{"nil logger", func() string { var nl *Logger; nl.Info(ctx, LogCatDebug, "x"); return thisLine() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf.Reset()
			want := tc.call()
			m := lastLine(t, buf)
			assert.Equal(t, want, get(m, "logger.file"))
			assert.Contains(t, get(m, "logger.method_name"), "TestCallerLocation")
		})
	}
}

func TestTaskContext(t *testing.T) {
	l, buf := newTestLogger(t)
	ctx := StartTask(context.Background(), "post-stay-medallia")

	task, ok := TaskFromContext(ctx)
	require.True(t, ok)
	assert.NotEmpty(t, task.RunID)

	time.Sleep(2 * time.Millisecond)
	l.Info(ctx, LogCatRunningTask, "task running", Status(StatusCatPending))

	m := lastLine(t, buf)
	assert.Equal(t, "post-stay-medallia", get(m, "task.name"))
	assert.Equal(t, task.RunID, get(m, "task.run_id"))
	assert.GreaterOrEqual(t, m["duration"], float64(2*time.Millisecond))
	assert.Nil(t, m["http"], "a task has no request attributes")
}

func TestRequestContext(t *testing.T) {
	l, buf := newTestLogger(t)
	ctx := WithRequest(context.Background(), RequestInfo{
		RequestID: "req-1",
		ClientIP:  "10.0.0.1",
		SessionID: "sess-1",
		APIKey:    "abcdefghijkl1234",
		Method:    "GET",
		Route:     "/users/:id",
		Path:      "/users/42",
	})
	ctx = With(ctx, String("user_id", "42"))

	l.Error(ctx, LogCatServiceOutput, "lookup failed", Err(fmt.Errorf("lookup: %w", errTest)))

	m := lastLine(t, buf)
	assert.Equal(t, "req-1", RequestID(ctx))
	assert.Equal(t, "req-1", get(m, "http.request_id"))
	assert.Equal(t, "GET", get(m, "http.method"))
	assert.Equal(t, "/users/:id", get(m, "http.route"))
	assert.Equal(t, "/users/42", get(m, "http.url_details.path"))
	assert.Equal(t, "10.0.0.1", get(m, "network.client.ip"))
	assert.Equal(t, "sess-1", get(m, "session.id"))
	assert.Equal(t, "****1234", m["api_key"])
	assert.Equal(t, "42", m["user_id"])
	assert.Equal(t, "*apilogger.testError", get(m, "error.kind"))
	assert.Equal(t, "lookup: test error", get(m, "error.message"))
	assert.NotNil(t, m["duration"])
}

type testError struct{}

func (testError) Error() string { return "test error" }

var errTest error = &testError{}

func TestMessageContext(t *testing.T) {
	l, buf := newTestLogger(t)
	ctx := StartTask(context.Background(), "loyalty-consumer")
	ctx = WithMessage(ctx, MessageInfo{
		System:        "kafka",
		Destination:   "loyalty.trips",
		ConsumerGroup: "loyalty-consumer",
		Partition:     3,
		Offset:        0,
		Key:           "acc-9",
	})

	l.Info(ctx, LogCatKafkaProcessMessage, "message processed")

	m := lastLine(t, buf)
	assert.Equal(t, "kafka", get(m, "messaging.system"))
	assert.Equal(t, "loyalty.trips", get(m, "messaging.destination"))
	assert.Equal(t, "loyalty-consumer", get(m, "messaging.consumer_group"))
	assert.Equal(t, float64(3), get(m, "messaging.partition"))
	assert.Equal(t, float64(0), get(m, "messaging.offset"), "offset 0 is a real offset")
	assert.Equal(t, "acc-9", get(m, "messaging.message_key"))
	assert.Equal(t, "loyalty-consumer", get(m, "task.name"))
}

func TestContextIsImmutable(t *testing.T) {
	parent := With(context.Background(), String("a", "1"))
	child1 := With(parent, String("b", "2"))
	child2 := With(parent, String("c", "3"))

	assert.Len(t, fromContext(parent).fields, 1)
	assert.Equal(t, "b", fromContext(child1).fields[1].Key)
	assert.Equal(t, "c", fromContext(child2).fields[1].Key)
}

func TestDatadogTags(t *testing.T) {
	l, buf := newTestLogger(t, WithService("rfes-service"), WithEnv("prod"), WithVersion("1.2.3"))
	l.Info(context.Background(), LogCatDebug, "x")

	m := lastLine(t, buf)
	assert.Equal(t, "rfes-service", m["dd.service"])
	assert.Equal(t, "prod", m["dd.env"])
	assert.Equal(t, "1.2.3", m["dd.version"])
}

func TestDatadogTagsFromEnv(t *testing.T) {
	t.Setenv("DD_SERVICE", "env-service")
	t.Setenv("DD_ENV", "")
	buf := &bytes.Buffer{}
	New(WithOutput(buf)).Info(context.Background(), LogCatDebug, "x")

	m := lastLine(t, buf)
	assert.Equal(t, "env-service", m["dd.service"])
	assert.NotContains(t, m, "dd.env", "empty tags are omitted")
}

// fakeTraceWrapper stands in for dd-trace-go's slog WrapHandler: it must see
// the context passed to the log call.
type fakeTraceWrapper struct{ slog.Handler }

type spanKey struct{}

func (h fakeTraceWrapper) Handle(ctx context.Context, r slog.Record) error {
	if id, ok := ctx.Value(spanKey{}).(string); ok {
		r.AddAttrs(slog.String("dd.trace_id", id))
	}
	return h.Handler.Handle(ctx, r)
}

func TestHandlerWrapperSeesContext(t *testing.T) {
	l, buf := newTestLogger(t, WithHandlerWrapper(func(h slog.Handler) slog.Handler { return fakeTraceWrapper{h} }))
	ctx := context.WithValue(context.Background(), spanKey{}, "trace-123")

	l.Info(ctx, LogCatDebug, "x")
	assert.Equal(t, "trace-123", lastLine(t, buf)["dd.trace_id"])

	// Plain slog calls through Slog() get the same treatment plus the
	// apilogger context.
	l.Slog().InfoContext(StartTask(ctx, "job"), "from slog")
	m := lastLine(t, buf)
	assert.Equal(t, "trace-123", m["dd.trace_id"])
	assert.Equal(t, "job", get(m, "task.name"))
}

func TestLevels(t *testing.T) {
	level := &slog.LevelVar{}
	level.Set(LevelWarn)
	l, buf := newTestLogger(t, WithLevel(level))
	ctx := context.Background()

	l.Debug(ctx, LogCatDebug, "no")
	l.Info(ctx, LogCatDebug, "no")
	l.Warn(ctx, LogCatDebug, "yes")
	assert.Len(t, lines(t, buf), 1)
	assert.False(t, l.Enabled(ctx, LevelInfo))

	level.Set(LevelDebug)
	l.Debug(ctx, LogCatDebug, "now yes")
	assert.Equal(t, "DEBUG", lastLine(t, buf)["level"])
}

func TestParseLevel(t *testing.T) {
	for in, want := range map[string]slog.Level{"": LevelInfo, "DEBUG": LevelDebug, "warning": LevelWarn, " error ": LevelError, "fatal": LevelFatal} {
		got, err := ParseLevel(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := ParseLevel("verbose")
	assert.Error(t, err)

	t.Setenv("LOG_LEVEL", "error")
	buf := &bytes.Buffer{}
	New(WithOutput(buf)).Warn(context.Background(), LogCatDebug, "filtered")
	assert.Empty(t, buf.String())
}

func TestFatal(t *testing.T) {
	l, buf := newTestLogger(t)
	code := -1
	orig := osExit
	osExit = func(c int) { code = c }
	t.Cleanup(func() { osExit = orig })

	l.Fatal(context.Background(), LogCatReadConfig, "config missing", Err(errors.New("no file")))

	assert.Equal(t, 1, code)
	m := lastLine(t, buf)
	assert.Equal(t, "FATAL", m["level"])
	assert.Equal(t, "*errors.errorString", get(m, "error.kind"))
}

func TestFieldsMapIsSorted(t *testing.T) {
	l, buf := newTestLogger(t)
	l.Info(context.Background(), LogCatDebug, "x", Fields{"b": 2, "a": 1, "err": errors.New("boom")}.List()...)

	line := buf.String()
	assert.Less(t, strings.Index(line, `"a":1`), strings.Index(line, `"b":2`))
	assert.Contains(t, line, `"err":"boom"`)
}

func TestMessageEscaping(t *testing.T) {
	l, buf := newTestLogger(t)
	l.Info(context.Background(), LogCatDebug, `quote " and newline`+"\n", String("k", `v"x`))

	m := lastLine(t, buf)
	assert.Equal(t, `quote " and newline`+"\n", m["message"])
	assert.Equal(t, `v"x`, m["k"])
}

func TestNilContextAndZeroCategory(t *testing.T) {
	l, buf := newTestLogger(t)
	//nolint:staticcheck // nil context must not panic
	l.Info(nil, LogCat{}, "no context")

	m := lastLine(t, buf)
	assert.Equal(t, "no context", m["message"])
	assert.NotContains(t, m, "category")
}

func TestDefaultIsNeverNil(t *testing.T) {
	defaultLogger.Store(nil)
	assert.NotNil(t, Default())
	assert.Same(t, Default(), Default())
	defaultLogger.Store(nil)
}

func TestTextFormat(t *testing.T) {
	l, buf := newTestLogger(t, WithFormat(FormatText))
	l.Info(StartTask(context.Background(), "job"), LogCatDebug, "hello")

	line := buf.String()
	assert.Contains(t, line, "level=INFO")
	assert.Contains(t, line, "message=hello")
	assert.Contains(t, line, "task.name=job")
	assert.Contains(t, line, "category.code=DBG001")
}

func TestConcurrentUse(t *testing.T) {
	l, buf := newTestLogger(t)
	SetDefault(l)
	t.Cleanup(func() { defaultLogger.Store(nil) })

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			ctx := WithRequest(context.Background(), RequestInfo{RequestID: fmt.Sprint(i)})
			l.Info(ctx, LogCatDebug, "a")
			Warnf(ctx, LogCatDebug, "b %d", i)
			l.Error(ctx, LogCatDebug, "c")
		})
	}
	wg.Wait()
	assert.Len(t, lines(t, buf), 150)
}

func TestStdLogger(t *testing.T) {
	l, buf := newTestLogger(t)
	l.StdLogger(LevelWarn).Print("from std log")

	m := lastLine(t, buf)
	assert.Equal(t, "WARN", m["level"])
	assert.Equal(t, "from std log", m["message"])
}

func TestMaskSecret(t *testing.T) {
	assert.Equal(t, "", MaskSecret(""))
	assert.Equal(t, "****", MaskSecret("short"))
	assert.Equal(t, "****wxyz", MaskSecret("abcdefghwxyz"))
}
