package wordpdf

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestToPDF(t *testing.T) {
	status, answer := http.StatusOK, "%PDF-1.7 made"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, hdr, err := r.FormFile("files")
		if err != nil {
			t.Error(err)
			return
		}
		data, _ := io.ReadAll(f)
		if r.URL.Path != "/forms/libreoffice/convert" || hdr.Filename != "contract.dotx" || string(data) != "word" {
			t.Errorf("sent %s %s %q", r.URL.Path, hdr.Filename, data)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	g := &Gotenberg{URL: srv.URL + "/"}
	convert := func() (string, error) {
		pdf, err := g.ToPDF(context.Background(), "../Ada's contract.DOTX", []byte("word"))
		return string(pdf), err
	}
	if pdf, err := convert(); err != nil || pdf != answer {
		t.Fatalf("%q %v", pdf, err)
	}
	answer = "<html>"
	if _, err := convert(); !errors.Is(err, ErrUnreadable) {
		t.Errorf("not a PDF: %v", err)
	}
	status = http.StatusBadRequest
	if _, err := convert(); !errors.Is(err, ErrUnreadable) {
		t.Errorf("a file it cannot read: %v", err)
	}
	status = http.StatusServiceUnavailable
	if _, err := convert(); err == nil || errors.Is(err, ErrUnreadable) {
		t.Errorf("a busy converter is not the file's fault: %v", err)
	}
}

func TestToPDFTimeout(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-done
	}))
	defer srv.Close()
	defer close(done)
	if _, err := (&Gotenberg{URL: srv.URL, Timeout: 50 * time.Millisecond}).ToPDF(context.Background(), "a.docx", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
