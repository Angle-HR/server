package errreport

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/getsentry/sentry-go"
	"github.com/go-chi/chi/v5"
)

// tagKeys are the log attributes a report may carry. Everything else in a log line, such as an email or user id,
// stays in the log.
var tagKeys = map[string]bool{
	"code": true, "method": true, "op": true, "region": true, "request_id": true, "route": true, "status": true,
}

const maxMessage = 300

var (
	links       = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://\S+`)
	emails      = regexp.MustCompile(`[^\s@"'<>()=]+@[^\s@"'<>()]+`)
	quoted      = regexp.MustCompile("\"[^\"]*\"|`[^`]*`|'[^']*'")
	pgDetail    = regexp.MustCompile(`=\([^)]*\)`)
	longNumbers = regexp.MustCompile(`\+?\d[\d\s().-]{5,}\d`)
	ids         = regexp.MustCompile(`\b[\w-]{12,}\b`)
	// dbName is a table, column or constraint, such as "users_email_key". It is worth keeping.
	dbName = regexp.MustCompile(`^.[a-z]+(_[a-z]+)+.$`)
)

// cleanMessage takes out addresses, emails, quoted text, long numbers and anything that looks like an id.
func cleanMessage(message string) string {
	message = links.ReplaceAllString(message, "[link]")
	message = emails.ReplaceAllString(message, "[email]")
	message = pgDetail.ReplaceAllString(message, "=([text])")
	message = quoted.ReplaceAllStringFunc(message, func(text string) string {
		if dbName.MatchString(text) {
			return text
		}
		return "[text]"
	})
	message = ids.ReplaceAllStringFunc(message, func(word string) string {
		if strings.ContainsAny(word, "0123456789") {
			return "[id]"
		}
		return word
	})
	message = longNumbers.ReplaceAllString(message, "[number]")
	if len(message) > maxMessage {
		message = message[:maxMessage]
		for !utf8.ValidString(message) {
			message = message[:len(message)-1]
		}
	}
	return message
}

// Route is the address pattern a request matched, such as /api/v1/jobs/{id}, never the address itself.
func Route(req *http.Request) string {
	if rc := chi.RouteContext(req.Context()); rc != nil {
		return rc.RoutePattern()
	}
	return ""
}

func panicError(v any) error {
	if err, ok := v.(error); ok {
		return err
	}
	return fmt.Errorf("%v", v)
}

// ourFrames drops the logging code from the end of the stack, so a report points at the code that failed.
func ourFrames(stack *sentry.Stacktrace) *sentry.Stacktrace {
	if stack == nil {
		return nil
	}
	end := len(stack.Frames)
	for end > 0 && isLogging(&stack.Frames[end-1]) {
		end--
	}
	stack.Frames = stack.Frames[:end]
	return stack
}

func isLogging(frame *sentry.Frame) bool {
	switch strings.TrimPrefix(frame.Module, "github.com/Angle-HR/server/pkg/") {
	case "log/slog", "runtime", "logger", "response":
		return true
	}
	return strings.HasSuffix(frame.AbsPath, "/pkg/errreport/errreport.go")
}
