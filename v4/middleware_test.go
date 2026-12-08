package apilogger

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMiddleware(t *testing.T) {
	l, buf := newTestLogger(t)

	var seen RequestInfo
	h := Middleware(HTTPConfig{Logger: l})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = RequestFromContext(r.Context())
		l.Info(r.Context(), LogCatServiceOutput, "in handler")
		w.WriteHeader(http.StatusNotFound)
	}))

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req.Header.Set("X-Request-ID", "upstream-id")
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.2")
	req.Header.Set("Api-Key", "abcdefghij9876")
	req.Header.Set("Session", "sess-9")
	req.Header.Set("User-Agent", "test-agent")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, "upstream-id", rec.Header().Get("X-Request-ID"))
	assert.Equal(t, "upstream-id", seen.RequestID)

	all := lines(t, buf)
	require.Len(t, all, 2)

	handlerLine, access := all[0], all[1]
	assert.Equal(t, "upstream-id", get(handlerLine, "http.request_id"))
	assert.Equal(t, "203.0.113.7", get(handlerLine, "network.client.ip"))
	assert.Equal(t, "****9876", handlerLine["api_key"])
	assert.Equal(t, "sess-9", get(handlerLine, "session.id"))

	assert.Equal(t, "WARN", access["level"], "4xx is logged as warn")
	assert.Equal(t, "http request", access["message"])
	assert.Equal(t, "REQ005", get(access, "category.code"))
	assert.Equal(t, float64(404), get(access, "http.status_code"))
	assert.Equal(t, "GET", get(access, "http.method"))
	assert.Equal(t, "/users/42", get(access, "http.url_details.path"))
	assert.Equal(t, "test-agent", get(access, "http.useragent"))
	assert.NotNil(t, access["duration"])
}

func TestMiddlewareGeneratesRequestIDAndDefaultsTo200(t *testing.T) {
	l, buf := newTestLogger(t)
	h := Middleware(HTTPConfig{Logger: l, IgnoreProxyHeaders: true})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))

	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	req.RemoteAddr = "192.0.2.1:5555"
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	id := rec.Header().Get("X-Request-ID")
	assert.NotEmpty(t, id)

	m := lastLine(t, buf)
	assert.Equal(t, "INFO", m["level"])
	assert.Equal(t, float64(200), get(m, "http.status_code"))
	assert.Equal(t, id, get(m, "http.request_id"))
	assert.Equal(t, "192.0.2.1", get(m, "network.client.ip"), "proxy headers ignored")
}

func TestMiddleware5xxAndSkipper(t *testing.T) {
	l, buf := newTestLogger(t)
	cfg := HTTPConfig{
		Logger:  l,
		Skipper: func(r *http.Request) bool { return r.URL.Path == "/health" },
	}
	h := Middleware(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, ok := RequestFromContext(r.Context())
			assert.False(t, ok, "skipped requests get no context")
			return
		}
		http.Error(w, "boom", http.StatusBadGateway)
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))
	assert.Empty(t, buf.String(), "skipped requests are not logged")

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/fail", nil))
	m := lastLine(t, buf)
	assert.Equal(t, "ERROR", m["level"])
	assert.Equal(t, float64(502), get(m, "http.status_code"))
}

func TestMiddlewareWithoutAccessLog(t *testing.T) {
	l, buf := newTestLogger(t)
	h := Middleware(HTTPConfig{Logger: l, DisableAccessLog: true})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Empty(t, buf.String())
}

func TestMiddlewareRejectsOversizedRequestID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", string(make([]byte, 200)))
	info := HTTPConfig{}.RequestInfo(req)
	assert.Len(t, info.RequestID, 36, "replaced by a generated uuid")
}
