package signature

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/url"
	"strings"
	"testing"
)

func svg(s string) string {
	return "data:image/svg+xml;charset=utf-8," + strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

const drawn = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="56 31.5 200 80"><path d="M60 35.5Q62 40 70.5 44L90 50M100 60h0" fill="none" stroke="#1c1c1c" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/></svg>`
const typed = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 148 32"><text x="4" y="23" textLength="140" lengthAdjust="spacingAndGlyphs" font-family="Inter, system-ui, sans-serif" font-size="21" font-weight="600" fill="#1c1c1c">Zoë &amp; “Łukasz”</text></svg>`

func TestWhatTheAppMakesStaysTheSame(t *testing.T) {
	for _, in := range []string{drawn, typed} {
		s, err := Parse(svg(in))
		if err != nil {
			t.Fatal(err)
		}
		got, err := url.PathUnescape(strings.SplitN(s.URL(), ",", 2)[1])
		if err != nil || got != in {
			t.Errorf("got  %s\nwant %s (%v)", got, in, err)
		}
		if again, err := Parse(s.URL()); err != nil || again.URL() != s.URL() {
			t.Errorf("read again: %v", err)
		}
	}
}

func TestAnythingElseIsRefused(t *testing.T) {
	box := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">`
	for name, in := range map[string]string{
		"empty": "", "words": "Ada", "link": "https://example.com/a.png", "html": "data:text/html,<b>x</b>", "gif": "data:image/gif;base64,R0lGOD",
		"script":      svg(box + `<script>alert(1)</script></svg>`),
		"image":       svg(box + `<image href="https://example.com/a.png"/></svg>`),
		"foreign":     svg(box + `<foreignObject><p>x</p></foreignObject></svg>`),
		"two":         svg(box + `<path d="M1 1h0"/><script/></svg>`),
		"nested":      svg(box + `<text><a href="x">Ada</a></text></svg>`),
		"entity":      svg(`<!DOCTYPE svg [<!ENTITY a "x">]>` + box + `<text>&a;</text></svg>`),
		"no box":      svg(`<svg><path d="M1 1h0"/></svg>`),
		"flat box":    svg(`<svg viewBox="0 0 0 10"><path d="M1 1h0"/></svg>`),
		"not a move":  svg(box + `<path d="L1 1"/></svg>`),
		"other steps": svg(box + `<path d="M1 1C1 1 1 1 1 1"/></svg>`),
		"NaN":         svg(box + `<path d="MNaN 1"/></svg>`),
		"far":         svg(box + `<path d="M99999 1"/></svg>`),
		"blank":       svg(box + `<text> </text></svg>`),
		"long name":   svg(box + `<text>` + strings.Repeat("a", 61) + `</text></svg>`),
		"many steps":  svg(box + `<path d="` + strings.Repeat("M1 1", 20001) + `"/></svg>`),
	} {
		if s, err := Parse(in); err == nil {
			t.Errorf("%s: read as %+v", name, s)
		}
	}
	// What an attribute adds is dropped.
	s, err := Parse(svg(box + `<path onload="alert(1)" style="x" d="M1 1h0"/></svg>`))
	if err != nil || strings.Contains(s.URL(), "alert") {
		t.Errorf("an attribute came through: %v", err)
	}
}

func picture(w, h int, c color.Color) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.Set(x, y, c)
		}
	}
	return m
}

func TestPictures(t *testing.T) {
	var p bytes.Buffer
	see := picture(2000, 600, color.NRGBA{0, 0, 0, 0})
	see.Set(1000, 300, color.Black)
	_ = png.Encode(&p, see)
	s, err := Parse(pngHead + base64.StdEncoding.EncodeToString(append(p.Bytes(), "EXTRA"...)))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Clean(); err != nil || s.Type != "image/png" || bytes.Contains(s.Picture, []byte("EXTRA")) {
		t.Fatalf("png: %s %v", s.Type, err)
	}
	if c, _, _ := image.DecodeConfig(bytes.NewReader(s.Picture)); c.Width != 1000 || c.Height != 300 {
		t.Errorf("png is %dx%d", c.Width, c.Height)
	}

	// A phone held upright saves a photo on its side: 200 wide and 400 high once it is turned, red at the top.
	side := picture(400, 200, color.White)
	for y := range 200 {
		for x := range 100 {
			side.Set(x, y, color.NRGBA{255, 0, 0, 255})
		}
	}
	var j bytes.Buffer
	_ = jpeg.Encode(&j, side, nil)
	exif := []byte("\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	photo := append(append([]byte{0xff, 0xd8}, exif...), j.Bytes()[2:]...)
	if s, err = Parse(jpegHead + base64.StdEncoding.EncodeToString(photo)); err != nil {
		t.Fatal(err)
	}
	if err = s.Clean(); err != nil {
		t.Fatal(err)
	}
	m, _, err := image.Decode(bytes.NewReader(s.Picture))
	if err != nil || m.Bounds().Dx() != 200 || m.Bounds().Dy() != 400 || bytes.Contains(s.Picture, []byte("Exif")) {
		t.Fatalf("photo is %v, %v", m.Bounds(), err)
	}
	if _, g, _, _ := m.At(100, 20).RGBA(); g > 0x4000 {
		t.Error("the top is not red")
	}
	if _, g, _, _ := m.At(100, 380).RGBA(); g < 0xc000 {
		t.Error("the foot is not white")
	}

	// A small file that says it is huge is not decoded.
	huge := bytes.Clone(p.Bytes())
	copy(huge[16:24], []byte{0, 1, 0, 0, 0, 1, 0, 0})
	s = &Signature{Picture: huge, Type: "image/png"}
	if err = s.Clean(); err == nil {
		t.Error("a huge picture was decoded")
	}
	s = &Signature{Picture: p.Bytes(), Type: "image/jpeg"}
	if err = s.Clean(); !errors.Is(err, ErrInvalid) {
		t.Errorf("a png called jpeg: %v", err)
	}
	of := func(n int) string { return pngHead + base64.StdEncoding.EncodeToString(make([]byte, n)) }
	if _, err = Parse(of(2 << 20)); err != nil {
		t.Errorf("2 MB: %v", err)
	}
	for _, n := range []int{2<<20 + 1, 2<<20 + 3, 6 << 20} {
		if _, err = Parse(of(n)); !errors.Is(err, ErrTooBig) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	for turn := 1; turn <= 8; turn++ {
		upright(picture(3, 2, color.White), turn)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(svg(drawn))
	f.Add(svg(typed))
	f.Fuzz(func(t *testing.T, in string) {
		s, err := Parse(in)
		if err != nil {
			return
		}
		if s.Picture != nil {
			_ = s.Clean()
			return
		}
		if again, err := Parse(s.URL()); err != nil || again.URL() != s.URL() {
			t.Errorf("%q does not come back: %v", in, err)
		}
	})
}
