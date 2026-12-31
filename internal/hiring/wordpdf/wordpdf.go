// Package wordpdf turns Word files into PDFs with a Gotenberg server, which runs LibreOffice. The files are untrusted
// and may link to other addresses: run the server where it cannot reach anything but its callers.
package wordpdf

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

// ErrUnreadable: the server is there, and could not make a PDF of this file.
var ErrUnreadable = fmt.Errorf("wordpdf: the file could not be converted: %w", applications.ErrUnreadableFile)

// errDown is any other failure: the server cannot be reached, is busy or takes too long.
func errDown(err error) error { return fmt.Errorf("wordpdf: %w: %w", applications.ErrNoWord, err) }

// maxPDF is the largest PDF taken back.
const maxPDF = 25 << 20

// direct sends the contract to the address it is given and nowhere else: no proxy, no redirects.
var direct = &http.Client{
	Transport:     &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 90 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var _ applications.WordConverter = (*Gotenberg)(nil)

// Gotenberg converts through a Gotenberg server.
type Gotenberg struct {
	URL     string        // http://gotenberg:3000
	Timeout time.Duration // whole conversion; default 20 seconds, which leaves time to scan
	Client  *http.Client
}

// ToPDF returns the file as a PDF. Only the extension of filename is used.
func (g *Gotenberg) ToPDF(ctx context.Context, filename string, data []byte) ([]byte, error) {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("files", "contract"+strings.ToLower(path.Ext(filename)))
	if err != nil {
		return nil, fmt.Errorf("wordpdf: %w", err)
	}
	if _, err = part.Write(data); err != nil {
		return nil, fmt.Errorf("wordpdf: %w", err)
	}
	if err = form.Close(); err != nil {
		return nil, fmt.Errorf("wordpdf: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.URL, "/")+"/forms/libreoffice/convert", &body)
	if err != nil {
		return nil, fmt.Errorf("wordpdf: %w", err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	client := g.Client
	if client == nil {
		client = direct
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errDown(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusBadRequest {
		return nil, ErrUnreadable
	}
	if res.StatusCode != http.StatusOK {
		return nil, errDown(fmt.Errorf("the converter answered %d", res.StatusCode))
	}
	pdf, err := io.ReadAll(io.LimitReader(res.Body, maxPDF+1))
	if err != nil {
		return nil, errDown(err)
	}
	if len(pdf) > maxPDF || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		return nil, ErrUnreadable
	}
	return pdf, nil
}
