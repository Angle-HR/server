package applicationsvc

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// slowly gives a body in pieces, longer than the server's read timeout.
type slowly struct{ r io.Reader }

func (s slowly) Read(p []byte) (int, error) {
	time.Sleep(2 * time.Millisecond)
	return s.r.Read(p[:min(len(p), 128<<10)])
}

// A real server with the service's own stack: files pass the limits that other requests are held to.
func TestUploadsPassTheLimitsOfOtherRequests(t *testing.T) {
	srv := httptest.NewUnstartedServer(newTestRouter(func(context.Context) error { return nil }))
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 150*time.Millisecond, 150*time.Millisecond
	srv.Start()
	defer srv.Close()

	post := func(path string, mb int) int {
		t.Helper()
		var form bytes.Buffer
		w := multipart.NewWriter(&form)
		f, _ := w.CreateFormFile("file", "contract.pdf")
		_, _ = f.Write(bytes.Repeat([]byte("x"), mb<<20))
		_ = w.Close()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/jobs/j/applications/a/"+path, slowly{&form})
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Origin", "http://localhost:3000")
		req.Header.Set("Cookie", "s=1")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s with %d MB: %v", path, mb, err)
		}
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode
	}
	// 503: the file was read, and this service has no storage or scanner.
	if got := post("offers/o/file", 9); got != http.StatusServiceUnavailable {
		t.Errorf("contract of 9 MB = %d", got)
	}
	if got := post("email-attachments", 4); got != http.StatusServiceUnavailable {
		t.Errorf("attachment of 4 MB = %d", got)
	}
	if got := post("email-attachments", 6); got != http.StatusRequestEntityTooLarge {
		t.Errorf("attachment of 6 MB = %d", got)
	}

	// Signing: somebody without a link is told so, however large the body, and declining stays small.
	for path, want := range map[string]int{"sign": http.StatusNotFound, "decline": http.StatusNotFound} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/public/offers/nope/"+path, strings.NewReader(`{"full_name":"`+strings.Repeat("x", 1<<10)+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost:3000")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s without a link = %d", path, res.StatusCode)
		}
	}
	if !uploadRoute.MatchString("/api/v1/public/offers/uk.t.x/sign") || uploadRoute.MatchString("/api/v1/public/offers/uk.t.x/decline") {
		t.Error("only signing takes a large body")
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/j/applications/a/offers", strings.NewReader(`{"title":"`+strings.Repeat("x", 2<<20)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:3000")
	req.Header.Set("Cookie", "s=1")
	rec := httptest.NewRecorder()
	newTestRouter(func(context.Context) error { return nil }).ServeHTTP(rec, req)
	if rec.Code < 400 || rec.Code >= 500 {
		t.Errorf("2 MB of JSON = %d %s", rec.Code, rec.Body)
	}
}
