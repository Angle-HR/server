package offerdoc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/go-pdf/fpdf"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

// MaxPages is the longest contract that can be uploaded.
const MaxPages = 100

// maxUnpacked is how much all pages together may unpack to, images not counted. They are unpacked again to put fields on.
const maxUnpacked = 64 << 20

var (
	blankLines = regexp.MustCompile(`\n{2,}`)
	labels     = regexp.MustCompile(`:\s*(\t|$)`)
)

// Contracts makes the PDF of a contract, and checks uploaded ones. It implements applications.ContractPDF.
type Contracts struct{}

var _ applications.ContractPDF = Contracts{}

func init() { api.DisableConfigDir() } // it would otherwise write its settings to the home folder

// size is a page as it is seen, in points.
type size struct{ w, h float64 }

// settings bound what a PDF may make the library do: a few hundred KB can unpack to gigabytes. Nothing is optimized, as
// that unpacks every page.
func settings() *model.Configuration {
	c := model.NewDefaultConfiguration()
	c.Optimize, c.OptimizeBeforeWriting, c.OptimizeResourceDicts = false, false, false
	c.Limits.MaxInputBytes = 32 << 20
	c.Limits.MaxObjectBytes = 8 << 20
	c.Limits.MaxStreamBytes = 32 << 20
	c.Limits.MaxDecodeBytes = 32 << 20
	c.Limits.MaxObjectCount = 200_000
	c.Limits.MaxXRefEntries = 200_000
	c.Limits.MaxObjectStreamCount = 10_000
	return c
}

// activeKeys and activeActions are what makes a PDF more than pages: scripts, files inside it, media, and actions that
// start programs or send data. A contract has no use for them, and it is opened by candidates. Links are fine.
var (
	activeKeys    = []string{"JS", "JavaScript", "EmbeddedFiles", "EF", "RichMediaContent", "RichMediaSettings", "XFA"}
	activeActions = []string{"JavaScript", "Launch", "SubmitForm", "ImportData", "GoToE", "GoToR", "Rendition", "Movie", "Sound", "RichMediaExecute"}
)

// active reports whether o holds any of them. Objects it refers to are looked at on their own.
func active(o types.Object, depth int) bool {
	if depth > 100 {
		return true // nested deeper than any real document
	}
	var d types.Dict
	switch v := o.(type) {
	case types.Dict:
		d = v
	case types.StreamDict:
		d = v.Dict
	case *types.StreamDict:
		d = v.Dict
	case types.ObjectStreamDict:
		d = v.Dict
	case *types.ObjectStreamDict:
		d = v.Dict
	case types.Array:
		for _, e := range v {
			if active(e, depth+1) {
				return true
			}
		}
	}
	for k, v := range d {
		if slices.Contains(activeKeys, k) {
			return true
		}
		if n, ok := v.(types.Name); ok && k == "S" && slices.Contains(activeActions, n.Value()) {
			return true
		}
		if active(v, depth+1) {
			return true
		}
	}
	return false
}

func hasActive(ctx context.Context, doc *model.Context) (bool, error) {
	for nr, e := range doc.Table {
		if e == nil || e.Free || e.Object == nil {
			continue
		}
		o := e.Object
		if lazy, ok := o.(types.LazyObjectStreamObject); ok {
			var err error
			if o, err = lazy.DecodedObject(ctx); err != nil {
				return false, fmt.Errorf("offerdoc: object %d: %w", nr, err)
			}
		}
		if active(o, 0) {
			return true, nil
		}
	}
	return false, nil
}

// guarded turns a panic of the PDF library, which reads untrusted files here, into an error.
func guarded(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("offerdoc: the PDF library stopped: %v", r)
	}
}

func readPages(ctx context.Context, pdf []byte) (out []size, err error) {
	defer guarded(&err)
	doc, err := api.ReadAndValidate(ctx, bytes.NewReader(pdf), settings())
	if err != nil {
		return nil, fmt.Errorf("offerdoc: read the PDF: %w", err)
	}
	if doc.Encrypt != nil {
		return nil, errors.New("offerdoc: the PDF is protected")
	}
	bad, err := hasActive(ctx, doc)
	if err != nil {
		return nil, err
	}
	if bad {
		return nil, applications.ErrActiveFile
	}
	if doc.PageCount < 1 || doc.PageCount > MaxPages {
		return nil, fmt.Errorf("offerdoc: the PDF has %d pages", doc.PageCount)
	}
	left := maxUnpacked
	for i := 1; i <= doc.PageCount; i++ {
		page, _, attrs, err := doc.PageDict(ctx, i, false)
		if err != nil {
			return nil, fmt.Errorf("offerdoc: page %d: %w", i, err)
		}
		content, err := doc.PageContent(page, i)
		if err != nil && !errors.Is(err, model.ErrNoContent) {
			return nil, fmt.Errorf("offerdoc: page %d: %w", i, err)
		}
		if left -= len(content); left < 0 {
			return nil, errors.New("offerdoc: the pages unpack to too much")
		}
		box := attrs.CropBox
		if box == nil {
			box = attrs.MediaBox
		}
		if box == nil || box.Width() <= 0 || box.Height() <= 0 {
			return nil, fmt.Errorf("offerdoc: page %d has no size", i)
		}
		s := size{box.Width(), box.Height()}
		if attrs.Rotate%180 != 0 {
			s.w, s.h = s.h, s.w
		}
		out = append(out, s)
	}
	return out, nil
}

// Pages implements applications.ContractPDF.
func (Contracts) Pages(ctx context.Context, pdf []byte) (int, error) {
	pages, err := readPages(ctx, pdf)
	if err != nil && ctx.Err() == nil && !errors.Is(err, applications.ErrActiveFile) {
		return 0, fmt.Errorf("%w: %w", applications.ErrUnreadableFile, err)
	}
	return len(pages), err
}

// Write implements applications.ContractPDF.
func (Contracts) Write(ctx context.Context, d *applications.ContractData) ([]byte, error) {
	if d.File != nil {
		return onFile(ctx, d)
	}
	p := newPDF(d.Title)
	words(p, d)
	return output(p)
}

// onFile puts the fields on the pages of an uploaded contract.
func onFile(ctx context.Context, d *applications.ContractData) (out []byte, err error) {
	pages, err := readPages(ctx, d.File)
	if err != nil {
		return nil, err
	}
	if len(d.Fields) == 0 {
		return d.File, nil
	}
	p := newPDF(d.Title)
	for i, s := range pages {
		p.AddPageFormat("P", fpdf.SizeType{Wd: s.w, Ht: s.h})
		unit := s.w / (appWidth - 2) // the app's page has a border around it
		for _, f := range d.Fields {
			if f.Part == i || (i == len(pages)-1 && f.Part > i) {
				field(p, d, f, f.X*unit, f.Y*unit, unit)
			}
		}
	}
	over, err := output(p)
	if err != nil {
		return nil, err
	}
	defer guarded(&err)
	mark, err := api.PDFMultiWatermarkForReadSeeker(ctx, bytes.NewReader(over), 1, 1, "scale:1 abs, rot:0, pos:c", true, false, types.POINTS)
	if err != nil {
		return nil, fmt.Errorf("offerdoc: fields of the contract: %w", err)
	}
	var buf bytes.Buffer
	if err = api.AddWatermarks(ctx, bytes.NewReader(d.File), &buf, nil, mark, settings()); err != nil {
		return nil, fmt.Errorf("offerdoc: put the fields on the contract: %w", err)
	}
	return buf.Bytes(), nil
}

func output(p *fpdf.Fpdf) ([]byte, error) {
	var buf bytes.Buffer
	if err := p.Output(&buf); err != nil {
		return nil, fmt.Errorf("offerdoc: %w", err)
	}
	return buf.Bytes(), nil
}
