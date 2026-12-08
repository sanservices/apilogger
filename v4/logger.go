// Package apilogger is the structured logger shared by SAN services, for both
// HTTP APIs and scheduled tasks (cron jobs, Knative functions, Kafka consumers).
//
// It is built on log/slog and writes one JSON object per line using Datadog's
// standard attribute names, so logs are parsed without a custom pipeline and,
// when the service is built with Orchestrion (or the handler is wrapped with
// dd-trace-go's slog integration), each line carries dd.trace_id and dd.span_id
// for log/trace correlation.
//
// Contextual data (task name and run id, request id, client ip, Kafka topic and
// offset, ...) travels in the context.Context, so every log call made with that
// context is enriched automatically. See StartTask, WithRequest, WithMessage,
// With and Middleware.
package apilogger

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// Log levels. LevelFatal is printed as "FATAL", which Datadog maps to the
// emergency/critical status.
const (
	LevelDebug = slog.LevelDebug
	LevelInfo  = slog.LevelInfo
	LevelWarn  = slog.LevelWarn
	LevelError = slog.LevelError
	LevelFatal = slog.Level(12)
)

// Format selects how log lines are encoded.
type Format int

const (
	// FormatJSON writes one JSON object per line. Use it in every deployed
	// environment: Datadog parses it without a custom pipeline.
	FormatJSON Format = iota

	// FormatText writes logfmt-style key=value lines, easier to read locally.
	FormatText
)

// Logger writes structured logs. It is safe for concurrent use; create one
// per process and share it, or use the package-level functions, which log
// through Default.
type Logger struct {
	sl *slog.Logger
}

type config struct {
	out       io.Writer
	level     slog.Leveler
	format    Format
	addSource bool
	service   string
	env       string
	version   string
	wrappers  []func(slog.Handler) slog.Handler
}

// Option configures a Logger created by New.
type Option func(*config)

// WithOutput sets where logs are written. Defaults to os.Stdout, which is
// where the Datadog agent collects container logs from.
func WithOutput(w io.Writer) Option {
	return func(c *config) { c.out = w }
}

// WithLevel sets the minimum level that is written. Pass a *slog.LevelVar to
// change it at runtime. Defaults to the LOG_LEVEL environment variable
// (debug, info, warn, error) or info when it is not set.
func WithLevel(level slog.Leveler) Option {
	return func(c *config) { c.level = level }
}

// WithFormat selects JSON (default) or text output.
func WithFormat(f Format) Option {
	return func(c *config) { c.format = f }
}

// WithoutSource omits the logger.method_name and logger.file attributes,
// which saves a runtime.Callers lookup per log line.
func WithoutSource() Option {
	return func(c *config) { c.addSource = false }
}

// WithService, WithEnv and WithVersion set Datadog's unified service tags on
// every line (dd.service, dd.env, dd.version). They default to the DD_SERVICE,
// DD_ENV and DD_VERSION environment variables and are omitted when empty.
func WithService(service string) Option {
	return func(c *config) { c.service = service }
}

// WithEnv sets dd.env. See WithService.
func WithEnv(env string) Option {
	return func(c *config) { c.env = env }
}

// WithVersion sets dd.version. See WithService.
func WithVersion(version string) Option {
	return func(c *config) { c.version = version }
}

// WithHandlerWrapper wraps the underlying slog.Handler. Use it to add trace
// correlation in services that use dd-trace-go without Orchestrion:
//
//	apilogger.New(apilogger.WithHandlerWrapper(slogtrace.WrapHandler))
//
// where slogtrace is github.com/DataDog/dd-trace-go/contrib/log/slog/v2.
// Services built with Orchestrion get this automatically and must not add it,
// or dd.trace_id and dd.span_id are written twice.
func WithHandlerWrapper(wrap func(slog.Handler) slog.Handler) Option {
	return func(c *config) {
		if wrap != nil {
			c.wrappers = append(c.wrappers, wrap)
		}
	}
}

// New returns a Logger. With no options it writes JSON to stdout at the level
// given by LOG_LEVEL (info by default), tagged with DD_SERVICE, DD_ENV and
// DD_VERSION when they are set.
func New(opts ...Option) *Logger {
	cfg := config{
		out:       os.Stdout,
		level:     levelFromEnv(),
		format:    FormatJSON,
		addSource: true,
		service:   os.Getenv("DD_SERVICE"),
		env:       os.Getenv("DD_ENV"),
		version:   os.Getenv("DD_VERSION"),
	}
	for _, opt := range opts {
		opt(&cfg)
	}

	hopts := &slog.HandlerOptions{
		AddSource:   cfg.addSource,
		Level:       cfg.level,
		ReplaceAttr: replaceAttr,
	}

	var h slog.Handler
	if cfg.format == FormatText {
		h = slog.NewTextHandler(cfg.out, hopts)
	} else {
		h = slog.NewJSONHandler(cfg.out, hopts)
	}
	for _, wrap := range cfg.wrappers {
		h = wrap(h)
	}

	// slog.New is the call Orchestrion instruments to inject dd.trace_id and
	// dd.span_id, so the handler must go through it.
	sl := slog.New(&contextHandler{next: h})

	var tags []any
	for _, t := range [][2]string{{"dd.service", cfg.service}, {"dd.env", cfg.env}, {"dd.version", cfg.version}} {
		if t[1] != "" {
			tags = append(tags, slog.String(t[0], t[1]))
		}
	}
	if len(tags) > 0 {
		sl = sl.With(tags...)
	}

	return &Logger{sl: sl}
}

func levelFromEnv() slog.Level {
	level, err := ParseLevel(os.Getenv("LOG_LEVEL"))
	if err != nil {
		return LevelInfo
	}
	return level
}

// ParseLevel converts debug, info, warn, warning, error or fatal (any case)
// to a level. An empty string is info.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return LevelDebug, nil
	case "", "info":
		return LevelInfo, nil
	case "warn", "warning":
		return LevelWarn, nil
	case "error":
		return LevelError, nil
	case "fatal":
		return LevelFatal, nil
	}
	return LevelInfo, fmt.Errorf("apilogger: unknown log level %q", s)
}

// replaceAttr renames slog's built-in keys to the ones Datadog recognizes
// without configuration: timestamp, level, message and logger.*.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.TimeKey:
		a.Key = "timestamp"
	case slog.MessageKey:
		a.Key = "message"
	case slog.LevelKey:
		if level, ok := a.Value.Any().(slog.Level); ok && level >= LevelFatal {
			a.Value = slog.StringValue("FATAL")
		}
	case slog.SourceKey:
		src, ok := a.Value.Any().(*slog.Source)
		if !ok || src == nil {
			return slog.Attr{}
		}
		return slog.Group("logger",
			slog.String("method_name", shortFuncName(src.Function)),
			slog.String("file", fmt.Sprintf("%s:%d", shortFile(src.File), src.Line)),
		)
	}
	return a
}

// shortFuncName turns "github.com/org/svc/internal/user.(*Service).Get" into
// "user.(*Service).Get".
func shortFuncName(fn string) string {
	if i := strings.LastIndexByte(fn, '/'); i >= 0 {
		return fn[i+1:]
	}
	return fn
}

// shortFile keeps the file name and its directory: "user/service.go".
func shortFile(path string) string {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return path
	}
	if j := strings.LastIndexByte(path[:i], '/'); j >= 0 {
		return path[j+1:]
	}
	return path
}

// callerSkip is the number of frames between runtime.Callers and the code
// that called a public logging function or method. Every public entry point
// calls Logger.log directly, so it is the same for all of them.
const callerSkip = 3

var osExit = os.Exit

func (l *Logger) log(ctx context.Context, level slog.Level, cat LogCat, msg string, fields []Field) {
	if ctx == nil {
		ctx = context.Background()
	}
	h := l.sl.Handler()
	if !h.Enabled(ctx, level) {
		return
	}

	var pc uintptr
	var pcs [1]uintptr
	if runtime.Callers(callerSkip, pcs[:]) > 0 {
		pc = pcs[0]
	}

	r := slog.NewRecord(time.Now(), level, msg, pc)
	if cat != (LogCat{}) {
		r.AddAttrs(cat.attr())
	}
	r.AddAttrs(fields...)
	_ = h.Handle(ctx, r)
}

func (l *Logger) orDefault() *Logger {
	if l == nil || l.sl == nil {
		return Default()
	}
	return l
}

// Debug logs at debug level. Fields are extra attributes, e.g.
// apilogger.Step("002") or apilogger.String("user_id", id).
func (l *Logger) Debug(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	l.orDefault().log(ctx, LevelDebug, cat, msg, fields)
}

// Debugf logs a formatted message at debug level.
func (l *Logger) Debugf(ctx context.Context, cat LogCat, format string, args ...any) {
	l.orDefault().log(ctx, LevelDebug, cat, fmt.Sprintf(format, args...), nil)
}

// Info logs at info level.
func (l *Logger) Info(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	l.orDefault().log(ctx, LevelInfo, cat, msg, fields)
}

// Infof logs a formatted message at info level.
func (l *Logger) Infof(ctx context.Context, cat LogCat, format string, args ...any) {
	l.orDefault().log(ctx, LevelInfo, cat, fmt.Sprintf(format, args...), nil)
}

// Warn logs at warn level.
func (l *Logger) Warn(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	l.orDefault().log(ctx, LevelWarn, cat, msg, fields)
}

// Warnf logs a formatted message at warn level.
func (l *Logger) Warnf(ctx context.Context, cat LogCat, format string, args ...any) {
	l.orDefault().log(ctx, LevelWarn, cat, fmt.Sprintf(format, args...), nil)
}

// Error logs at error level. Pass the error with apilogger.Err(err) so it is
// written as error.kind and error.message, which Datadog Error Tracking reads.
func (l *Logger) Error(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	l.orDefault().log(ctx, LevelError, cat, msg, fields)
}

// Errorf logs a formatted message at error level.
func (l *Logger) Errorf(ctx context.Context, cat LogCat, format string, args ...any) {
	l.orDefault().log(ctx, LevelError, cat, fmt.Sprintf(format, args...), nil)
}

// Fatal logs at fatal level and exits the process with status 1. Use it only
// during startup; deferred functions do not run.
func (l *Logger) Fatal(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	l.orDefault().log(ctx, LevelFatal, cat, msg, fields)
	osExit(1)
}

// Fatalf logs a formatted message at fatal level and exits with status 1.
func (l *Logger) Fatalf(ctx context.Context, cat LogCat, format string, args ...any) {
	l.orDefault().log(ctx, LevelFatal, cat, fmt.Sprintf(format, args...), nil)
	osExit(1)
}

// Enabled reports whether a message at level would be written, to skip
// building expensive fields.
func (l *Logger) Enabled(ctx context.Context, level slog.Level) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	return l.orDefault().sl.Enabled(ctx, level)
}

// Slog returns a *slog.Logger that writes through this Logger, including the
// context enrichment, for libraries that accept one (Echo v5's e.Logger, for
// example). Use its *Context methods so the context is not lost.
func (l *Logger) Slog() *slog.Logger {
	return l.orDefault().sl
}

// StdLogger returns a standard library *log.Logger that writes each line as a
// message at level, for libraries that only accept that type (http.Server's
// ErrorLog, for example).
func (l *Logger) StdLogger(level slog.Level) *log.Logger {
	return slog.NewLogLogger(l.orDefault().sl.Handler(), level)
}

var defaultLogger atomic.Pointer[Logger]

// Default returns the logger used by the package-level functions. Until
// SetDefault is called it is New() with no options.
func Default() *Logger {
	if l := defaultLogger.Load(); l != nil {
		return l
	}
	defaultLogger.CompareAndSwap(nil, New())
	return defaultLogger.Load()
}

// SetDefault makes l the logger used by the package-level functions, by
// slog's package-level functions and by the standard log package, so output
// from libraries is also JSON and reaches Datadog parsed.
func SetDefault(l *Logger) {
	if l == nil || l.sl == nil {
		return
	}
	defaultLogger.Store(l)
	slog.SetDefault(l.sl)
}

// Debug logs at debug level through Default.
func Debug(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	Default().log(ctx, LevelDebug, cat, msg, fields)
}

// Debugf logs a formatted message at debug level through Default.
func Debugf(ctx context.Context, cat LogCat, format string, args ...any) {
	Default().log(ctx, LevelDebug, cat, fmt.Sprintf(format, args...), nil)
}

// Info logs at info level through Default.
func Info(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	Default().log(ctx, LevelInfo, cat, msg, fields)
}

// Infof logs a formatted message at info level through Default.
func Infof(ctx context.Context, cat LogCat, format string, args ...any) {
	Default().log(ctx, LevelInfo, cat, fmt.Sprintf(format, args...), nil)
}

// Warn logs at warn level through Default.
func Warn(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	Default().log(ctx, LevelWarn, cat, msg, fields)
}

// Warnf logs a formatted message at warn level through Default.
func Warnf(ctx context.Context, cat LogCat, format string, args ...any) {
	Default().log(ctx, LevelWarn, cat, fmt.Sprintf(format, args...), nil)
}

// Error logs at error level through Default.
func Error(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	Default().log(ctx, LevelError, cat, msg, fields)
}

// Errorf logs a formatted message at error level through Default.
func Errorf(ctx context.Context, cat LogCat, format string, args ...any) {
	Default().log(ctx, LevelError, cat, fmt.Sprintf(format, args...), nil)
}

// Fatal logs at fatal level through Default and exits with status 1.
func Fatal(ctx context.Context, cat LogCat, msg string, fields ...Field) {
	Default().log(ctx, LevelFatal, cat, msg, fields)
	osExit(1)
}

// Fatalf logs a formatted message at fatal level through Default and exits
// with status 1.
func Fatalf(ctx context.Context, cat LogCat, format string, args ...any) {
	Default().log(ctx, LevelFatal, cat, fmt.Sprintf(format, args...), nil)
	osExit(1)
}
