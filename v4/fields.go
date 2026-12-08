package apilogger

import (
	"errors"
	"log/slog"
	"reflect"
	"sort"
)

// Field is one key/value attribute of a log line. Any slog.Attr is a Field,
// so slog.String, slog.Int, slog.Group and friends can be used directly.
type Field = slog.Attr

// Field constructors, re-exported from log/slog.
var (
	String   = slog.String
	Int      = slog.Int
	Int64    = slog.Int64
	Uint64   = slog.Uint64
	Float64  = slog.Float64
	Bool     = slog.Bool
	Time     = slog.Time
	Duration = slog.Duration
	Any      = slog.Any
	Group    = slog.Group
)

// Fields is a map of attributes, kept for code migrating from the v3 *WF
// functions. Prefer passing Field values: they keep their order.
type Fields map[string]any

// List returns the fields sorted by key, so output is deterministic.
func (f Fields) List() []Field {
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	list := make([]Field, 0, len(keys))
	for _, k := range keys {
		if err, ok := f[k].(error); ok {
			list = append(list, slog.String(k, err.Error()))
			continue
		}
		list = append(list, slog.Any(k, f[k]))
	}
	return list
}

// Err writes err as error.kind and error.message, the attributes Datadog
// Error Tracking groups errors by. A nil error adds nothing.
func Err(err error) Field {
	if err == nil {
		return Field{}
	}
	return slog.Group("error",
		slog.String("kind", errorKind(err)),
		slog.String("message", err.Error()),
	)
}

// errorKind returns the type of the innermost error that is not a plain
// fmt.Errorf or errors.New wrapper, e.g. "*pq.Error" or "*url.Error".
func errorKind(err error) string {
	kind := reflect.TypeOf(err).String()
	for e := errors.Unwrap(err); e != nil; e = errors.Unwrap(e) {
		k := reflect.TypeOf(e).String()
		if k != "*fmt.wrapError" && k != "*errors.errorString" {
			kind = k
		}
	}
	return kind
}

// Status writes the outcome of a step (Passed, Pending, Failed, ...) as
// "outcome". It is not written as "status" because Datadog reserves that
// attribute for the log level.
func Status(s StatusCat) Field {
	return slog.String("outcome", s.Type)
}

// Step writes the step identifier of a task, e.g. "002".
func Step(step string) Field {
	return slog.String("step", step)
}
