package errreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
)

const testDSN = "http://key@localhost/1"

// setup turns reporting on with a transport that keeps what would be sent. These tests share the package's one
// reporter, so they don't run in parallel.
func setup(t *testing.T) (sent *sentry.MockTransport, log *slog.Logger, out *bytes.Buffer) {
	t.Helper()
	sent = &sentry.MockTransport{}
	if err := start(testDSN, "staging", sent); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { active.Store(nil) })
	out = &bytes.Buffer{}
	return sent, slog.New(Wrap(slog.NewTextHandler(out, nil))), out
}

func TestReportHoldsNoPersonalDetails(t *testing.T) {
	sent, log, out := setup(t)
	err := fmt.Errorf(`save "Ada Synthetic": dial postgres://u:hunter2@db/x: ada@example.com +44 7700 900123 `+
		`3f2b8c1e-aaaa-4bbb-8ccc-1234567890ab: %w`, errors.New(`violates "users_email_key" Key (email)=(ada)`))
	log.With("service", "org").Error("internal error", "err", err, "email", "ada@example.com", "user_id", "u-1",
		"path", "/offers/secret-token", "route", "/offers/{token}", "status", 500)

	events := sent.Events()
	if len(events) != 1 {
		t.Fatalf("sent %d reports, want 1", len(events))
	}
	body, _ := json.Marshal(events[0])
	for _, leak := range []string{"Ada", "ada", "hunter2", "7700", "3f2b8c1e", "secret-token", "u-1"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("report contains %q: %s", leak, body)
		}
	}
	for _, want := range []string{"users_email_key", "/offers/{token}", `"status":"500"`, "staging"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("report lacks %q: %s", want, body)
		}
	}
	if !strings.Contains(out.String(), "secret-token") {
		t.Error("the log line itself should not change")
	}
	frames := events[0].Exception[0].Stacktrace.Frames
	if last := frames[len(frames)-1]; last.Function != "TestReportHoldsNoPersonalDetails" {
		t.Errorf("report points at %s, want the code that logged the error", last.Function)
	}
}

func TestWhatIsReported(t *testing.T) {
	tests := []struct {
		name string
		log  func(*slog.Logger)
		want int
	}{
		{"a warning", func(l *slog.Logger) { l.Warn("slow") }, 0},
		{"a visitor who left", func(l *slog.Logger) {
			l.Error("internal error", "err", fmt.Errorf("query: %w", context.Canceled))
		}, 0},
		{"the same error again", func(l *slog.Logger) {
			for range 5 {
				l.Error("internal error", "err", errors.New("down"))
			}
		}, 1},
		{"two different errors", func(l *slog.Logger) {
			l.Error("internal error", "err", errors.New("down"))
			l.Error("internal error", "err", errors.New("full"))
		}, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sent, log, _ := setup(t)
			tc.log(log)
			if got := len(sent.Events()); got != tc.want {
				t.Errorf("sent %d reports, want %d", got, tc.want)
			}
		})
	}
}

func TestPanicIsReportedAndStillAnswered(t *testing.T) {
	sent, _, _ := setup(t)
	r := chi.NewRouter()
	r.Use(chimiddleware.Recoverer, Panics)
	r.Get("/offers/{token}", func(http.ResponseWriter, *http.Request) { panic("boom") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/offers/secret-token", http.NoBody))

	if w.Code != http.StatusInternalServerError {
		t.Errorf("answered %d, want 500", w.Code)
	}
	events := sent.Events()
	if len(events) != 1 || events[0].Exception[0].Value != "boom" || events[0].Transaction != "/offers/{token}" {
		t.Fatalf("unexpected reports: %+v", events)
	}
}

func TestExitReportsWhyAProgramStopped(t *testing.T) {
	sent, _, _ := setup(t)
	Exit(errors.New("no database"))
	if len(sent.Events()) != 1 {
		t.Error("nothing was reported")
	}
}

func TestOffWithoutDSN(t *testing.T) {
	t.Setenv("ERROR_DSN", "")
	if err := Start("staging"); err != nil || active.Load() != nil {
		t.Fatalf("err = %v, reporter = %v", err, active.Load())
	}
	Exit(errors.New("no database")) // must not crash
}

func TestBadDSNIsNotQuoted(t *testing.T) {
	t.Setenv("ERROR_DSN", "nonsense-value")
	if err := Start("staging"); err == nil || strings.Contains(err.Error(), "nonsense") {
		t.Fatalf("err = %v", err)
	}
}
