package offerdoc

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

// rawPDF puts a PDF together from its objects, numbered from 1; the first is the catalog.
func rawPDF(objs ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	at := make([]int, 0, len(objs))
	for i, o := range objs {
		at = append(at, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range at {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// packed is a page's content of mb megabytes that takes a few KB.
func packed(mb int) string {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	for range mb {
		_, _ = w.Write(bytes.Repeat([]byte(" "), 1<<20))
	}
	_ = w.Close()
	return fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", z.Len(), z.String())
}

const (
	onePage = "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"
	aPage   = "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << >> /Contents 4 0 R %s >>"
	nothing = "<< /Length 0 >>\nstream\n\nendstream"
)

func TestActiveContentIsRefused(t *testing.T) {
	link := `/Annots [<< /Type /Annot /Subtype /Link /Rect [0 0 9 9] /A << /S /URI /URI (https://example.com) >> >>]`
	run := `/Annots [<< /Type /Annot /Subtype /Link /Rect [0 0 9 9] /A << /S /Launch /F (cmd.exe) >> >>]`
	for name, c := range map[string]struct {
		root, page string
		refused    bool
	}{
		"plain":  {"", "", false},
		"link":   {"", link, false},
		"script": {"/OpenAction << /S /JavaScript /JS (app.alert(1)) >>", "", true},
		"launch": {"", run, true},
		"files":  {"/Names << /EmbeddedFiles << /Names [(a) << /Type /Filespec /F (a) /UF (a) /EF << /F 5 0 R >> >>] >> >>", "", true},
	} {
		pdf := rawPDF("<< /Type /Catalog /Pages 2 0 R "+c.root+" >>", onePage, fmt.Sprintf(aPage, c.page), nothing,
			"<< /Type /EmbeddedFile /Length 0 >>\nstream\n\nendstream")
		_, err := Contracts{}.Pages(context.Background(), pdf)
		if errors.Is(err, applications.ErrActiveFile) != c.refused || (!c.refused && err != nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFilesThatUnpackToTooMuchAreRefused(t *testing.T) {
	const pages = 40
	objs, kids := []string{"<< /Type /Catalog /Pages 2 0 R >>", ""}, ""
	for i := range pages {
		kids += fmt.Sprintf("%d 0 R ", 3+2*i)
		objs = append(objs, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << >> /Contents %d 0 R >>", 4+2*i), packed(20))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, pages)
	for name, pdf := range map[string][]byte{
		"one page":   rawPDF("<< /Type /Catalog /Pages 2 0 R >>", onePage, fmt.Sprintf(aPage, ""), packed(1024)),
		"many pages": rawPDF(objs...),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := Contracts{}.Pages(context.Background(), pdf)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, applications.ErrUnreadableFile) {
			t.Errorf("%s: %v", name, err)
		}
		used := (after.TotalAlloc - before.TotalAlloc) >> 20
		t.Logf("%s: %d KB used %d MB", name, len(pdf)>>10, used)
		if used > 600 {
			t.Errorf("%s: %d KB took %d MB", name, len(pdf)>>10, used)
		}
	}
}
