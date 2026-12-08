package apilogger

import (
	"context"
	"net"
	"net/http"
	"strings"
)

// Default request header names read by Middleware.
const (
	HeaderRequestID = "X-Request-ID"
	HeaderSession   = "Session"
	HeaderAPIKey    = "Api-Key"
)

// HTTPConfig configures Middleware. The zero value is ready to use. Its
// RequestInfo and LogRequest methods are exported so the same behavior can be
// wired into routers or gRPC interceptors that are not net/http middleware.
type HTTPConfig struct {
	// Logger writes the access log. Nil means Default().
	Logger *Logger

	// DisableAccessLog turns off the one-line-per-request access log. The
	// request is still added to the context.
	DisableAccessLog bool

	// Skipper skips requests (health checks, metrics) entirely: no context
	// and no access log.
	Skipper func(r *http.Request) bool

	// Header names. Empty means HeaderRequestID, HeaderSession and
	// HeaderAPIKey.
	RequestIDHeader string
	SessionHeader   string
	APIKeyHeader    string

	// IgnoreProxyHeaders uses only the connection address as client ip.
	// By default X-Forwarded-For and X-Real-IP, set by the load balancer,
	// are used first.
	IgnoreProxyHeaders bool
}

func (c HTTPConfig) logger() *Logger {
	if c.Logger == nil {
		return Default()
	}
	return c.Logger
}

// RequestIDHeaderName returns the header the request id is read from and
// written to.
func (c HTTPConfig) RequestIDHeaderName() string {
	if c.RequestIDHeader != "" {
		return c.RequestIDHeader
	}
	return HeaderRequestID
}

// Skip reports whether r is skipped by c.Skipper.
func (c HTTPConfig) Skip(r *http.Request) bool {
	return c.Skipper != nil && c.Skipper(r)
}

// RequestInfo reads the request id, session, api key, client ip, method, path
// and user agent of r. The request id is generated when the header is absent.
func (c HTTPConfig) RequestInfo(r *http.Request) RequestInfo {
	session := c.SessionHeader
	if session == "" {
		session = HeaderSession
	}
	apiKey := c.APIKeyHeader
	if apiKey == "" {
		apiKey = HeaderAPIKey
	}

	id := r.Header.Get(c.RequestIDHeaderName())
	if id == "" || len(id) > 128 {
		id = newID()
	}

	return RequestInfo{
		RequestID: id,
		ClientIP:  c.clientIP(r),
		SessionID: r.Header.Get(session),
		APIKey:    r.Header.Get(apiKey),
		Method:    r.Method,
		Path:      r.URL.Path,
		UserAgent: r.UserAgent(),
	}
}

func (c HTTPConfig) clientIP(r *http.Request) string {
	if !c.IgnoreProxyHeaders {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first, _, _ := strings.Cut(xff, ",")
			if ip := strings.TrimSpace(first); ip != "" {
				return ip
			}
		}
		if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// LogRequest writes the access log line for a finished request: info for
// 1xx-3xx, warn for 4xx and error for 5xx. ctx must be the request context,
// so the line carries the request attributes, duration and trace id. err is
// the error returned by the handler, if any.
func (c HTTPConfig) LogRequest(ctx context.Context, status int, err error) {
	if c.DisableAccessLog {
		return
	}
	level := LevelInfo
	switch {
	case status >= 500:
		level = LevelError
	case status >= 400:
		level = LevelWarn
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var fields []Field
	if err != nil {
		fields = append(fields, Err(err))
	}
	c.logger().log(withStatusCode(ctx, status), level, LogCatHTTPRequest, "http request", fields)
}

// Middleware returns net/http middleware that stores the request in the
// context (see RequestInfo), echoes the request id in the response header,
// and writes an access log line when the request finishes.
//
// Wrap the handler: http.ListenAndServe(addr, apilogger.Middleware(cfg)(mux)).
// Put the Datadog tracing wrapper outside it (or build with Orchestrion) so the
// request context already holds the span and every line, including the access
// log, carries dd.trace_id.
func Middleware(cfg HTTPConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.Skip(r) {
				next.ServeHTTP(w, r)
				return
			}

			info := cfg.RequestInfo(r)
			ctx := WithRequest(r.Context(), info)
			w.Header().Set(cfg.RequestIDHeaderName(), info.RequestID)

			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r.WithContext(ctx))

			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			cfg.LogRequest(ctx, status, nil)
		})
	}
}

// statusRecorder captures the status code written by the handler.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 || s.status < 200 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush, Hijack, etc.
func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}
