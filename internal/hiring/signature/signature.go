// Package signature reads the signatures people put on contracts: data URLs of an image that was drawn, typed or
// uploaded (lib/contracts/signature-image.ts of the web app). They come from people who are not signed in and are shown
// to the company, so nothing is kept as it came: a drawing is rebuilt from its lines, a typed name from its letters, and
// a picture is made again from its pixels.
package signature

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/image/draw"
)

// Limits.
const (
	// MaxPictureBytes is the largest picture that can be uploaded.
	MaxPictureBytes = 2 << 20
	maxDrawing      = 1 << 20
	maxSteps        = 20000
	maxLetters      = 60
	maxAt           = 10000
	maxPixels       = 25_000_000 // a 24 megapixel photo
	// keptWidth and keptHeight are what a picture is made to fit: sharp at the size of a signature.
	keptWidth, keptHeight = 1000, 500

	ink    = "#1c1c1c"
	stroke = 4
)

// Errors.
var (
	ErrInvalid = errors.New("signature: not a signature")
	ErrTooBig  = errors.New("signature: the picture is too large")
)

// Step is one move of the pen: M x y, L x y, Q cx cy x y, or h, a dot where the pen is.
type Step struct {
	Do byte
	At [4]float64
}

// Signature is one of a drawing, a typed name or a picture.
type Signature struct {
	// X, Y, Width and Height are the box a drawing or a name is in.
	X, Y, Width, Height float64
	Steps               []Step
	Text                string
	Picture             []byte
	// Type is image/png or image/jpeg, of Picture.
	Type string
}

const (
	svgHead  = "data:image/svg+xml"
	pngHead  = "data:image/png;base64,"
	jpegHead = "data:image/jpeg;base64,"
)

// Parse reads a signature's data URL. A picture is not decoded yet: scan it, then call Clean.
func Parse(v string) (*Signature, error) {
	switch {
	case strings.HasPrefix(v, svgHead):
		rest := strings.TrimPrefix(strings.TrimPrefix(v, svgHead), ";charset=utf-8")
		if !strings.HasPrefix(rest, ",") || len(rest) > 3*maxDrawing {
			return nil, ErrInvalid
		}
		svg, err := url.PathUnescape(rest[1:])
		if err != nil || len(svg) > maxDrawing || !utf8.ValidString(svg) {
			return nil, ErrInvalid
		}
		return parseSVG(svg)
	case strings.HasPrefix(v, pngHead), strings.HasPrefix(v, jpegHead):
		kind, raw := "image/png", strings.TrimPrefix(v, pngHead)
		if strings.HasPrefix(v, jpegHead) {
			kind, raw = "image/jpeg", strings.TrimPrefix(v, jpegHead)
		}
		if len(raw) > base64.StdEncoding.EncodedLen(MaxPictureBytes) {
			return nil, ErrTooBig
		}
		b, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(b) == 0 {
			return nil, ErrInvalid
		}
		if len(b) > MaxPictureBytes {
			return nil, ErrTooBig
		}
		return &Signature{Picture: b, Type: kind}, nil
	}
	return nil, ErrInvalid
}

var number = regexp.MustCompile(`^-?\d{1,6}(\.\d{1,6})?$`)

func numbers(s string, want int) ([]float64, bool) {
	f := strings.Fields(s)
	if len(f) != want {
		return nil, false
	}
	out := make([]float64, want)
	for i, v := range f {
		if !number.MatchString(v) {
			return nil, false
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || math.Abs(n) > maxAt {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// parseSVG takes only what the web app makes: an svg with one path or one text in it.
func parseSVG(svg string) (*Signature, error) {
	dec := xml.NewDecoder(strings.NewReader(svg))
	var s Signature
	depth, seen, inText := 0, 0, false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrInvalid
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch {
			case depth == 1 && t.Name.Local == "svg" && s.Width == 0:
				box, ok := numbers(attr(t, "viewBox"), 4)
				if !ok || box[2] <= 0 || box[3] <= 0 {
					return nil, ErrInvalid
				}
				s.X, s.Y, s.Width, s.Height = box[0], box[1], box[2], box[3]
			case depth == 2 && seen == 0 && t.Name.Local == "path":
				seen++
				if s.Steps, err = parsePath(attr(t, "d")); err != nil {
					return nil, err
				}
			case depth == 2 && seen == 0 && t.Name.Local == "text":
				seen++
				inText = true
			default:
				return nil, ErrInvalid
			}
		case xml.EndElement:
			depth--
			inText = false
		case xml.CharData:
			if inText {
				s.Text += string(t)
			} else if strings.TrimSpace(string(t)) != "" {
				return nil, ErrInvalid
			}
		default: // comments, instructions, doctypes
			return nil, ErrInvalid
		}
	}
	if len(s.Steps) > 0 {
		return &s, nil
	}
	s.Text = strings.Join(strings.Fields(s.Text), " ")
	if s.Text == "" || utf8.RuneCountInString(s.Text) > maxLetters || strings.ContainsFunc(s.Text, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, ErrInvalid
	}
	return &s, nil
}

var step = regexp.MustCompile(`([MLQh])([^MLQh]*)`)

func parsePath(d string) ([]Step, error) {
	found := step.FindAllStringSubmatchIndex(d, maxSteps+1)
	if len(found) == 0 || len(found) > maxSteps {
		return nil, ErrInvalid
	}
	out, end := make([]Step, 0, len(found)), 0
	for i, m := range found {
		if m[0] != end { // something else in between
			return nil, ErrInvalid
		}
		end = m[1]
		s := Step{Do: d[m[2]]}
		if i == 0 && s.Do != 'M' {
			return nil, ErrInvalid
		}
		want := map[byte]int{'M': 2, 'L': 2, 'Q': 4, 'h': 1}[s.Do]
		n, ok := numbers(d[m[4]:m[5]], want)
		if !ok || (s.Do == 'h' && n[0] != 0) {
			return nil, ErrInvalid
		}
		copy(s.At[:], n)
		out = append(out, s)
	}
	if end != len(d) {
		return nil, ErrInvalid
	}
	return out, nil
}

// Clean makes a picture again from its pixels, upright and no larger than a signature needs. What else was in the file
// is gone: where a photo was taken, for one. The others are clean once parsed.
func (s *Signature) Clean() error {
	if s.Picture == nil {
		return nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(s.Picture))
	if err != nil || "image/"+format != s.Type || cfg.Width < 1 || cfg.Height < 1 {
		return ErrInvalid
	}
	if cfg.Width > maxPixels/cfg.Height {
		return ErrTooBig
	}
	src, _, err := image.Decode(bytes.NewReader(s.Picture))
	if err != nil {
		return ErrInvalid
	}
	turn := orientation(s.Picture)
	b := src.Bounds()
	w, h := float64(b.Dx()), float64(b.Dy())
	fitW, fitH := float64(keptWidth), float64(keptHeight)
	if turn >= 5 { // lies on its side
		fitW, fitH = fitH, fitW
	}
	scale := min(1, fitW/w, fitH/h)
	small := image.NewNRGBA(image.Rect(0, 0, max(1, int(w*scale)), max(1, int(h*scale))))
	draw.ApproxBiLinear.Scale(small, small.Bounds(), src, b, draw.Src, nil)
	up := upright(small, turn)
	var out bytes.Buffer
	if up.Opaque() {
		s.Type, err = "image/jpeg", jpeg.Encode(&out, up, &jpeg.Options{Quality: 88})
	} else {
		s.Type, err = "image/png", png.Encode(&out, up)
	}
	if err != nil {
		return fmt.Errorf("signature: write the picture: %w", err)
	}
	s.Picture = out.Bytes()
	return nil
}

// upright undoes the way a camera was held (EXIF orientation 1 to 8).
func upright(in *image.NRGBA, turn int) *image.NRGBA {
	if turn < 2 || turn > 8 {
		return in
	}
	w, h := in.Rect.Dx(), in.Rect.Dy()
	ow, oh := w, h
	if turn >= 5 {
		ow, oh = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, ow, oh))
	for y := range h {
		for x := range w {
			var tx, ty int
			switch turn {
			case 2:
				tx, ty = w-1-x, y
			case 3:
				tx, ty = w-1-x, h-1-y
			case 4:
				tx, ty = x, h-1-y
			case 5:
				tx, ty = y, x
			case 6:
				tx, ty = h-1-y, x
			case 7:
				tx, ty = h-1-y, w-1-x
			case 8:
				tx, ty = y, w-1-x
			}
			copy(out.Pix[out.PixOffset(tx, ty):][:4], in.Pix[in.PixOffset(x, y):][:4])
		}
	}
	return out
}

// orientation reads the EXIF orientation of a JPEG, or 1.
func orientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xff || b[1] != 0xd8 {
		return 1
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xff && b[i+1] != 0xda; {
		size := int(binary.BigEndian.Uint16(b[i+2:]))
		if size < 2 || i+2+size > len(b) {
			return 1
		}
		part := b[i+4 : i+2+size]
		if b[i+1] != 0xe1 || !bytes.HasPrefix(part, []byte("Exif\x00\x00")) {
			i += 2 + size
			continue
		}
		t := part[6:]
		if len(t) < 8 {
			return 1
		}
		var order binary.ByteOrder = binary.BigEndian
		if t[0] == 'I' {
			order = binary.LittleEndian
		}
		at := int64(order.Uint32(t[4:]))
		if at+2 > int64(len(t)) {
			return 1
		}
		n := int64(order.Uint16(t[at:]))
		for e := at + 2; n > 0 && e+12 <= int64(len(t)); e, n = e+12, n-1 {
			if order.Uint16(t[e:]) == 0x0112 {
				if v := int(order.Uint16(t[e+8:])); v >= 1 && v <= 8 {
					return v
				}
				return 1
			}
		}
		return 1
	}
	return 1
}

func num(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

// URL is the signature as a data URL, made from what was read and nothing else.
func (s *Signature) URL() string {
	if s.Picture != nil {
		return "data:" + s.Type + ";base64," + base64.StdEncoding.EncodeToString(s.Picture)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="%s %s %s %s">`, num(s.X), num(s.Y), num(s.Width), num(s.Height))
	if s.Text != "" {
		fmt.Fprintf(&b, `<text x="4" y="23" textLength="%s" lengthAdjust="spacingAndGlyphs" font-family="Inter, system-ui, sans-serif" font-size="21" font-weight="600" fill="%s">`,
			num(max(s.Width-8, 1)), ink)
		_ = xml.EscapeText(&b, []byte(s.Text))
		b.WriteString("</text>")
	} else {
		b.WriteString(`<path d="`)
		for _, st := range s.Steps {
			b.WriteByte(st.Do)
			switch st.Do {
			case 'h':
				b.WriteByte('0')
			case 'Q':
				b.WriteString(num(st.At[0]) + " " + num(st.At[1]) + " " + num(st.At[2]) + " " + num(st.At[3]))
			default:
				b.WriteString(num(st.At[0]) + " " + num(st.At[1]))
			}
		}
		fmt.Fprintf(&b, `" fill="none" stroke="%s" stroke-width="%d" stroke-linecap="round" stroke-linejoin="round"/>`, ink, stroke)
	}
	b.WriteString("</svg>")
	return svgHead + ";charset=utf-8," + strings.ReplaceAll(url.QueryEscape(b.String()), "+", "%20")
}

// StrokeWidth is how thick the lines of a drawing are, in its own units.
const StrokeWidth = stroke
