// Package logging configures the service logger and request-level logs.
package logging

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultLevel is used when neither log_level nor IMAGE_CACHE_LOG_LEVEL is set.
const DefaultLevel = "info"

// Detail keys recorded by request handlers. They are emitted only when debug
// logging is enabled.
const (
	DetailRoute    = "route"
	DetailUpstream = "upstream"
	DetailCache    = "cache"
	DetailSource   = "source"
)

// ParseLevel accepts the service's supported log levels. An empty value means
// info so old configurations keep working without an explicit field.
func ParseLevel(value string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("invalid log level %q: expected debug, info, warn, or error", strings.TrimSpace(value))
	}
}

// New creates a text structured logger that writes to stderr, matching the
// stream used by the service's original standard-log output.
func New(level string) (*slog.Logger, error) {
	parsed, err := ParseLevel(level)
	if err != nil {
		return nil, err
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: parsed})), nil
}

// RedactURL removes credentials, query values, and fragments before a URL is
// written to a log field. Upstream and peer URLs are configured by operators
// and may contain secrets even though that is not recommended.
func RedactURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

type detailsKey struct{}

type requestDetails struct {
	mu     sync.Mutex
	values map[string]string
}

// Note adds a request-scoped detail that RequestLogger emits when debug
// logging is enabled. It is a no-op when the request was not wrapped by
// RequestLogger, which keeps proxy tests and direct callers unaffected.
func Note(ctx context.Context, key, value string) {
	details, _ := ctx.Value(detailsKey{}).(*requestDetails)
	if details == nil || key == "" {
		return
	}
	details.mu.Lock()
	details.values[key] = value
	details.mu.Unlock()
}

func (d *requestDetails) attrs() []slog.Attr {
	d.mu.Lock()
	defer d.mu.Unlock()
	keys := make([]string, 0, len(d.values))
	for key := range d.values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	attrs := make([]slog.Attr, 0, len(keys))
	for _, key := range keys {
		attrs = append(attrs, slog.String(key, d.values[key]))
	}
	return attrs
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status != 0 {
		return
	}
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(body)
}

// Unwrap keeps http.ResponseController usable through the middleware.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func requestLevel(status int) slog.Level {
	switch {
	case status >= http.StatusInternalServerError:
		return slog.LevelError
	case status >= http.StatusBadRequest:
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}

// RequestLogger logs one summary per received request after the handler
// completes. Successful requests are info, 4xx responses are warn, and 5xx
// responses are error. At debug level, route/cache/source details recorded by
// handlers are added to the same event.
func RequestLogger(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		details := &requestDetails{values: make(map[string]string)}
		ctx := context.WithValue(r.Context(), detailsKey{}, details)
		r = r.WithContext(ctx)
		recorder := &statusRecorder{ResponseWriter: w}
		defer func() {
			status := recorder.status
			if status == 0 {
				status = http.StatusOK
			}
			attrs := []slog.Attr{
				slog.String("method", r.Method),
				slog.String("host", r.Host),
				slog.String("path", r.URL.Path),
				slog.Int("status", status),
				slog.Duration("duration", time.Since(started)),
			}
			if logger.Enabled(ctx, slog.LevelDebug) {
				attrs = append(attrs, details.attrs()...)
			}
			logger.LogAttrs(ctx, requestLevel(status), "http request", attrs...)
		}()
		next.ServeHTTP(recorder, r)
	})
}
