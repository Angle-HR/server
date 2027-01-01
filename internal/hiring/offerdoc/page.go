package offerdoc

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomedium"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"

	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/signature"
)

// A4 in points.
const (
	pageWidth  = 595.28
	pageHeight = 841.89
)

// The web app draws a contract on a page 800 wide (components/contracts/contract-document.tsx), and fields are placed
// in its units. px turns those into points on A4.
const (
	appWidth = 800
	appPad   = 78 // its padding, and the page's 1 wide border
	appGap   = 20 // between paragraphs
	appTab   = 328
)

func px(v float64) float64 { return v * pageWidth / appWidth }

// The Go fonts hold Latin, Greek and Cyrillic.
const (
	fontText   = "text"
	fontStrong = "strong"
	fontItalic = "italic"
	fontMono   = "mono"
)

var fontFiles = map[string][]byte{fontText: goregular.TTF, fontStrong: gomedium.TTF, fontItalic: goitalic.TTF, fontMono: gomono.TTF}

var glyphs = sync.OnceValue(func() *sfnt.Font {
	f, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		panic(err) // the font is compiled in
	}
	return f
})

// printable replaces the characters the fonts do not have with ?, which would otherwise be left out unseen.
func printable(s string) string {
	var buf sfnt.Buffer
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r > math.MaxUint16 {
			return '?'
		}
		if i, err := glyphs().GlyphIndex(&buf, r); err != nil || i == 0 {
			return '?'
		}
		return r
	}, s)
}

func newPDF(title string) *fpdf.Fpdf {
	p := fpdf.New("P", "pt", "A4", "")
	p.SetMargins(px(appPad), px(appPad), px(appPad))
	p.SetAutoPageBreak(false, 0)
	p.SetCellMargin(0)
	for name, ttf := range fontFiles {
		p.AddUTF8FontFromBytes(name, "", ttf)
	}
	p.SetTitle(title, true)
	return p
}

// ---- words ----

type partStyle struct {
	font         string
	size, height float64 // in the app's units
}

var (
	styleTitle   = partStyle{fontStrong, 21.1, 21.1 * 1.4}
	styleHeading = partStyle{fontStrong, 15.9, 15.9 * 1.4}
	styleText    = partStyle{fontText, 13, 19.5}
)

type part struct {
	text  string
	style partStyle
}

// partsOf splits a contract's words as the web app does (contractParts in lib/contracts/contract.ts): fields hang from
// these by position.
func partsOf(body string) []part {
	var out []part
	for _, t := range blankLines.Split(strings.ReplaceAll(body, "\r\n", "\n"), -1) {
		switch {
		case strings.TrimSpace(t) == "":
		case strings.HasPrefix(t, "## "):
			out = append(out, part{t[3:], styleHeading})
		case strings.HasPrefix(t, "# "):
			out = append(out, part{t[2:], styleTitle})
		default:
			out = append(out, part{t, styleText})
		}
	}
	return out
}

// lines wraps a part's words to the page. A line with tabs is a row of labels and is left as it is.
func (pt part) lines(p *fpdf.Fpdf) []string {
	p.SetFont(pt.style.font, "", px(pt.style.size))
	var out []string
	for _, l := range strings.Split(printable(pt.text), "\n") {
		if l == "" || strings.Contains(l, "\t") {
			out = append(out, l)
			continue
		}
		out = append(out, p.SplitText(l, pageWidth-2*px(appPad))...)
	}
	return out
}

// drawing is something at a place on a page, drawn once every page is there.
type drawing struct {
	page int
	draw func()
}

// words lays a contract's words out on new pages with its fields on top. It returns how far down the last page they go.
func words(p *fpdf.Fpdf, d *applications.ContractData) float64 {
	top, bottom := px(appPad), pageHeight-px(appPad)
	var later []drawing
	p.AddPage()
	page, y := 1, top
	next := func() {
		p.AddPage()
		page, y = page+1, top
	}
	parts := partsOf(d.Body)
	for i, pt := range parts {
		var fields []applications.ContractField
		for _, f := range d.Fields {
			if f.Part == i || (i == len(parts)-1 && f.Part > i) { // one whose paragraph has gone stays with the last
				fields = append(fields, f)
			}
		}
		lines, lh := pt.lines(p), px(pt.style.height)
		height := float64(len(lines)) * lh
		if labels.MatchString(pt.text) { // a line of labels keeps room for the fields under them
			for _, f := range fields {
				height = max(height, px(f.Y+f.Height))
			}
		}
		// Kept on one page: a paragraph with fields, and a heading with the start of what follows.
		need := lh
		switch {
		case len(fields) > 0:
			need = height
		case pt.style != styleText:
			need = height + px(appGap) + 2*px(styleText.height)
		}
		if y > top && y+min(need, bottom-top) > bottom {
			next()
		}
		type at struct {
			page int
			y    float64
		}
		where := make([]at, 0, len(lines))
		started := page
		for _, l := range lines {
			if y+lh > bottom+0.01 {
				next()
			}
			where = append(where, at{page, y})
			p.SetFont(pt.style.font, "", px(pt.style.size))
			p.SetTextColor(28, 28, 28)
			x := px(appPad)
			for col, cell := range strings.Split(l, "\t") {
				x = max(x, px(appPad+float64(col)*appTab))
				p.SetXY(x, y)
				w := p.GetStringWidth(cell)
				p.CellFormat(w, lh, cell, "", 0, "L", false, 0, "")
				x += w
			}
			y += lh
		}
		if page == started {
			y = max(y, where[0].y+height)
		}
		for _, f := range fields {
			n := min(max(int(px(f.Y)/lh), 0), len(where)-1)
			on, fy := where[n].page, where[n].y+px(f.Y)-float64(n)*lh
			if fy+px(f.Height) > pageHeight { // dragged below the last words of a full page
				on, fy = on+1, top
				for page < on {
					next()
				}
			}
			if on == page {
				y = max(y, fy+px(f.Height))
			}
			later = append(later, drawing{on, func() { field(p, d, f, px(f.X), fy, px(1)) }})
		}
		y += px(appGap)
	}
	for _, l := range later {
		p.SetPage(l.page)
		l.draw()
	}
	p.SetPage(page)
	return y
}

// ---- fields ----

var fieldLabels = map[string]string{"signature": "Signature", "date": "Date", "text": "Text", "full_name": "Full name",
	"date_signed": "Date signed", "checkbox": "", "company": "Company"}

// field draws a field: what is known of it, or an empty box that says what goes there. unit is one of the app's.
func field(p *fpdf.Fpdf, d *applications.ContractData, f applications.ContractField, x, y, unit float64) {
	w, h := f.Width*unit, f.Height*unit
	value, font := "", fontText
	candidate := f.Party == "candidate"
	given := ""
	if candidate {
		given = d.Values[f.ID]
	}
	switch {
	case f.Kind == "signature" && given != "":
		if sig, err := signature.Parse(given); err == nil {
			sign(p, sig, x, y, w, max(f.Height, 42)*unit) // as high as the web app shows it
			return
		}
		value, font = d.SignedName, fontItalic
	case f.Kind == "checkbox" && given == "true":
		tick(p, x+w/2, y+h/2, 14*unit)
		return
	case f.Kind == "date" && given != "":
		value = day(given)
	case f.Kind == "text" && given != "":
		value = given
	case f.Kind == "company":
		value = d.Company
	case f.Kind == "full_name" && candidate:
		value = d.CandidateName
	case f.Kind == "signature" && candidate:
		value, font = d.SignedName, fontItalic
	case f.Kind == "date_signed" && candidate && d.SignedAt != nil:
		value = day(d.SignedAt.UTC().Format("2006-01-02"))
	}
	size, pad := min(13*unit, h*0.7), 4*unit
	if value != "" {
		p.SetTextColor(28, 28, 28)
	} else {
		value, size, font = fieldLabels[f.Kind], min(10*unit, h*0.6), fontText
		p.SetDrawColor(150, 150, 150)
		p.SetLineWidth(unit * 0.8)
		p.Rect(x, y, w, h, "D")
		p.SetTextColor(120, 120, 120)
	}
	value = printable(value)
	p.SetFont(font, "", size)
	if room := w - 2*pad; p.GetStringWidth(value) > room && room > 0 {
		p.SetFontSize(max(size*room/p.GetStringWidth(value), size*0.5))
		if r := []rune(value); p.GetStringWidth(value) > room { // cut here; the signature page has all of it
			for len(r) > 1 && p.GetStringWidth(string(r)+"…") > room {
				r = r[:len(r)-1]
			}
			value = string(r) + "…"
		}
	}
	p.SetXY(x+pad, y)
	p.CellFormat(max(w-2*pad, 1), h, value, "", 0, "LM", false, 0, "")
}

// day is a date as the web app shows it on a contract.
func day(iso string) string {
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return iso
	}
	return t.Format("02 / 01 / 2006")
}

func tick(p *fpdf.Fpdf, cx, cy, side float64) {
	p.SetDrawColor(28, 28, 28)
	p.SetLineWidth(side * 0.07)
	p.Rect(cx-side/2, cy-side/2, side, side, "D")
	p.SetLineWidth(side * 0.12)
	p.MoveTo(cx-side*0.27, cy)
	p.LineTo(cx-side*0.07, cy+side*0.22)
	p.LineTo(cx+side*0.29, cy-side*0.22)
	p.DrawPath("D")
}

// sign draws a signature as large as fits the box, on its left and in the middle.
func sign(p *fpdf.Fpdf, s *signature.Signature, x, y, w, h float64) {
	sw, sh := s.Width, s.Height
	name, opts := "", fpdf.ImageOptions{}
	if s.Picture != nil {
		opts.ImageType = strings.TrimPrefix(s.Type, "image/")
		name = fmt.Sprintf("signature-%x", sha256.Sum256(s.Picture))
		info := p.RegisterImageOptionsReader(name, opts, bytes.NewReader(s.Picture))
		if info == nil || p.Err() {
			return
		}
		sw, sh = info.Width(), info.Height()
	}
	if sw <= 0 || sh <= 0 {
		return
	}
	scale := min(w/sw, h/sh)
	y += (h - sh*scale) / 2
	p.SetDrawColor(28, 28, 28)
	p.SetTextColor(28, 28, 28)
	switch {
	case s.Picture != nil:
		p.ImageOptions(name, x, y, sw*scale, sh*scale, false, opts, 0, "")
	case s.Text != "":
		text := printable(s.Text)
		p.SetFont(fontStrong, "", 21*scale)
		if room, wide := (sw-8)*scale, p.GetStringWidth(text); room > 0 && wide > room {
			p.SetFontSize(21 * scale * room / wide)
		}
		p.Text(x+4*scale, y+23*scale, text)
	default:
		px := func(v float64) float64 { return x + (v-s.X)*scale }
		py := func(v float64) float64 { return y + (v-s.Y)*scale }
		p.SetLineWidth(signature.StrokeWidth * scale)
		p.SetLineCapStyle("round")
		p.SetLineJoinStyle("round")
		for _, st := range s.Steps {
			switch st.Do {
			case 'M':
				p.MoveTo(px(st.At[0]), py(st.At[1]))
			case 'L':
				p.LineTo(px(st.At[0]), py(st.At[1]))
			case 'Q':
				p.CurveTo(px(st.At[0]), py(st.At[1]), px(st.At[2]), py(st.At[3]))
			case 'h':
				p.LineTo(p.GetX()+0.01, p.GetY())
			}
		}
		p.DrawPath("D")
		p.SetLineCapStyle("butt")
		p.SetLineJoinStyle("miter")
	}
}

func stamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("2 January 2006, 15:04 UTC")
}
