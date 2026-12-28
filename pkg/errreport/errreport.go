// Package errreport sends errors the services log to a Sentry-compatible server (GlitchTip).
//
// It is off until ERROR_DSN is set. A report is built from a list of allowed parts, see clean.go: request bodies,
// addresses, users and headers are never sent. It only adds to the logs, which stay as they are.
package errreport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
)

const (
	// repeatAfter is how long the same error stays quiet after it was sent, so an outage is not thousands of reports.
	repeatAfter = 10 * time.Minute
	// maxRemembered bounds the memory of what was sent.
	maxRemembered = 500
	flushTimeout  = 3 * time.Second
)

type reporter struct {
	client  *sentry.Client
	service string

	mu   sync.Mutex
	sent map[string]time.Time
}

var active atomic.Pointer[reporter]

// Start turns reporting on when ERROR_DSN is set. A bad DSN is logged by the caller, never fatal.
func Start(environment string) error {
	dsn := strings.TrimSpace(os.Getenv("ERROR_DSN"))
	if dsn == "" {
		return nil
	}
	return start(dsn, environment, nil)
}

func start(dsn, environment string, transport sentry.Transport) error {
	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn:         dsn,
		Environment: environment,
		Release:     os.Getenv("ERROR_RELEASE"),
		Transport:   transport,
		// The default integrations add the machine, its modules and its environment.
		Integrations: func([]sentry.Integration) []sentry.Integration { return nil },
	})
	if err != nil {
		return errors.New("ERROR_DSN is not a valid DSN") // the cause quotes the DSN
	}
	active.Store(&reporter{client: client, service: filepath.Base(os.Args[0]), sent: map[string]time.Time{}})
	return nil
}

// Wrap returns a handler that logs through next and also reports records at error level.
func Wrap(next slog.Handler) slog.Handler { return &handler{next: next} }

type handler struct{ next slog.Handler }

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &handler{next: h.next.WithAttrs(attrs)}
}

func (h *handler) WithGroup(name string) slog.Handler { return &handler{next: h.next.WithGroup(name)} }

func (h *handler) Handle(ctx context.Context, rec slog.Record) error { //nolint:gocritic // slog.Handler's signature
	if rec.Level >= slog.LevelError {
		if r := active.Load(); r != nil {
			var cause error
			tags := map[string]string{}
			rec.Attrs(func(a slog.Attr) bool {
				if err, ok := a.Value.Any().(error); ok {
					cause = err
				} else if tagKeys[a.Key] {
					tags[a.Key] = a.Value.String()
				}
				return true
			})
			r.report(rec.Message, cause, tags)
		}
	}
	return h.next.Handle(ctx, rec)
}

// Exit reports why a program stopped and waits for reports still on their way. Call it before os.Exit.
func Exit(err error) {
	r := active.Load()
	if r == nil {
		return
	}
	r.report("stopped", err, nil)
	r.client.Flush(flushTimeout)
}

// Panics reports a panic in a request, then lets it carry on to the recovery middleware outside it.
func Panics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if r := active.Load(); r != nil && v != http.ErrAbortHandler { //nolint:errorlint // compared as chi does
				r.report("panic", panicError(v), map[string]string{"method": req.Method, "route": Route(req)})
			}
			panic(v)
		}()
		next.ServeHTTP(w, req)
	})
}

func (r *reporter) report(message string, cause error, tags map[string]string) {
	// The visitor left before the answer was ready: not a fault.
	if errors.Is(cause, context.Canceled) {
		return
	}
	value := ""
	if cause != nil {
		value = cleanMessage(cause.Error())
	}
	if !r.isNew(message + "\n" + value + "\n" + tags["route"]) {
		return
	}
	event := sentry.NewEvent()
	event.Level = sentry.LevelError
	event.Transaction = tags["route"]
	event.Tags = map[string]string{"service": r.service}
	for key, tag := range tags {
		if tag != "" {
			event.Tags[key] = tag
		}
	}
	event.Exception = []sentry.Exception{{Type: message, Value: value, Stacktrace: ourFrames(sentry.NewStacktrace())}}
	r.client.CaptureEvent(event, nil, nil)
}

func (r *reporter) isNew(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if at, ok := r.sent[key]; ok && now.Sub(at) < repeatAfter {
		return false
	}
	if len(r.sent) >= maxRemembered {
		clear(r.sent)
	}
	r.sent[key] = now
	return true
}
