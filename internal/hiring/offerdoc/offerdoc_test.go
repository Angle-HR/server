package offerdoc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-pdf/fpdf"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

var at = time.Date(2027, 1, 4, 10, 30, 0, 0, time.UTC)

// check reads a PDF back and returns its pages. With OFFERDOC_OUT set it is saved there, to be looked at.
func check(t *testing.T, name string, pdf []byte) []size {
	t.Helper()
	if dir := os.Getenv("OFFERDOC_OUT"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, name+".pdf"), pdf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pages, err := readPages(context.Background(), pdf)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return pages
}

func signedOffer() *applications.DocumentData {
	return &applications.DocumentData{
		Offer: applications.Offer{Title: "Offer of employment: Engineer", Body: "Dear Zoë,\n\nWe are pleased to offer you the role — welcome 🎉.", Compensation: "£50,000",
			StartDate: "2027-02-01", SignedAt: &at, SignedName: "Zoë Łukasz", DocHash: strings.Repeat("ab", 32)},
		Company: "Acme", JobTitle: "Engineer", CandidateName: "Zoë Łukasz", ConsentHash: strings.Repeat("cd", 32), SignerIP: "203.0.113.9",
		SignerAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36",
		Events:      []applications.OfferEvent{{Type: "sent", CreatedAt: at, Data: json.RawMessage(`{}`)}, {Type: "signed", IP: "203.0.113.9", CreatedAt: at}},
	}
}

const contractWords = "# CONTRACT OF EMPLOYMENT\n\nThis agreement is between Acme Ltd, 1 High Street, London and Zoë Łukasz.\n\n## 1. Job\n\n" +
	"You are employed as an Engineer, full-time, from 1 February 2027. Your place of work is our office, and you may be asked to work at other places when the business reasonably needs it.\n\n" +
	"## 2. Pay\n\nYour pay is GBP 39,000 a year, paid monthly.\n\nSIGNATURE:\tSIGNATURE:\n\nDATE:\tNAME:"

func contractFields() []applications.ContractField {
	f := func(id, party, kind string, part int, x, y, w, h float64) applications.ContractField {
		return applications.ContractField{ID: id, Party: party, Kind: kind, Part: part, X: x, Y: y, Width: w, Height: h}
	}
	return []applications.ContractField{
		f("a", "candidate", "signature", 6, 78, 24, 160, 26), f("b", "company", "signature", 6, 406, 24, 160, 26),
		f("c", "candidate", "date_signed", 7, 78, 24, 124, 26), f("d", "company", "full_name", 7, 406, 24, 140, 26),
		f("e", "candidate", "checkbox", 9, 650, 24, 26, 26), f("g", "company", "company", 7, 560, 24, 124, 26),
	}
}

func TestWrite(t *testing.T) {
	pdf, err := Write(context.Background(), signedOffer())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "signed-letter", pdf)); n != 2 {
		t.Errorf("letter and audit trail: %d pages", n)
	}
	d := signedOffer()
	d.Offer.Body, d.Offer.Document = contractWords, &applications.OfferDocument{Source: applications.SourceTemplate, Body: contractWords, Fields: contractFields()}
	if pdf, err = Write(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "signed-contract", pdf)); n != 2 {
		t.Errorf("contract and audit trail: %d pages", n)
	}
}

func TestContractOfWords(t *testing.T) {
	d := &applications.ContractData{Title: "Engineer", Company: "Acme", CandidateName: "Zoë Łukasz", Body: contractWords, Fields: contractFields()}
	pdf, err := Contracts{}.Write(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "contract", pdf)); n != 1 {
		t.Errorf("%d pages", n)
	}
	// Long, with a field far below the last words and one inside a paragraph longer than a page.
	long := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 220)
	d.Body = long + "\n\n" + strings.Repeat("Another clause of the agreement.\n\n", 30) + "SIGNATURE:"
	d.Fields = append(contractFields(), applications.ContractField{ID: "z", Party: "candidate", Kind: "text", Part: 31, X: 78, Y: 1500, Width: 104, Height: 26},
		applications.ContractField{ID: "y", Party: "candidate", Kind: "text", Part: 0, X: 300, Y: 1200, Width: 104, Height: 26})
	if pdf, err = (Contracts{}).Write(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "contract-long", pdf)); n < 3 {
		t.Errorf("a long contract has %d pages", n)
	}
	// Nothing to read in it does not stop it.
	for _, body := range []string{"", "\t", "\n", "# ", "日本語 🎉"} {
		if _, err = (Contracts{}).Write(context.Background(), &applications.ContractData{Body: body, Fields: contractFields()}); err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func uploaded(t *testing.T) []byte {
	t.Helper()
	p := fpdf.New("P", "pt", "A4", "")
	p.SetFont("Helvetica", "", 14)
	for _, words := range []string{"Page one", "Page two, turned", "Page three"} {
		p.AddPage()
		p.Text(60, 100, words)
	}
	flat, err := output(p)
	if err != nil {
		t.Fatal(err)
	}
	var turned bytes.Buffer
	if err = api.Rotate(context.Background(), bytes.NewReader(flat), &turned, 90, []string{"2"}, model.NewDefaultConfiguration()); err != nil {
		t.Fatal(err)
	}
	return turned.Bytes()
}

func TestContractFromFile(t *testing.T) {
	file := uploaded(t)
	n, err := Contracts{}.Pages(context.Background(), file)
	if err != nil || n != 3 {
		t.Fatalf("%d pages: %v", n, err)
	}
	d := &applications.ContractData{Title: "Engineer", Company: "Acme", CandidateName: "Zoë Łukasz", File: file}
	same, err := Contracts{}.Write(context.Background(), d)
	if err != nil || !bytes.Equal(same, file) {
		t.Errorf("without fields the file is as it was: %v", err)
	}
	for i, f := range contractFields() {
		f.Part = i % 4 // 3 is past the end, so on the last page
		f.Y += 200
		d.Fields = append(d.Fields, f)
	}
	pdf, err := Contracts{}.Write(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	pages := check(t, "uploaded", pdf)
	if len(pages) != 3 || pages[1].w < pages[1].h {
		t.Errorf("pages = %v", pages)
	}
}

func TestUnreadableFiles(t *testing.T) {
	var locked bytes.Buffer
	conf := model.NewAESConfiguration("", "owner", 256)
	if err := api.Encrypt(context.Background(), bytes.NewReader(uploaded(t)), &locked, conf); err != nil {
		t.Fatal(err)
	}
	for name, pdf := range map[string][]byte{"cut short": uploaded(t)[:300], "words": []byte("%PDF-1.7 hello"), "protected": locked.Bytes()} {
		if _, err := (Contracts{}).Pages(context.Background(), pdf); !errors.Is(err, applications.ErrUnreadableFile) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if _, err := (Contracts{}).Pages(ctx, uploaded(t)); errors.Is(err, applications.ErrUnreadableFile) {
		t.Errorf("a request that ended is not the file's fault: %v", err)
	}
}

const (
	drawnURL = "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%20viewBox%3D%2256%2030%20260%2090%22%3E%3Cpath%20d%3D%22M60%2080Q90%2010%20110%2060Q130%20110%20150%2070Q170%2030%20190%2075Q210%20110%20240%2060L310%2050M250%20100h0%22%2F%3E%3C%2Fsvg%3E"
	typedURL = "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%20viewBox%3D%220%200%20138%2032%22%3E%3Ctext%3EZo%C3%AB%20%C5%81ukasz%3C%2Ftext%3E%3C%2Fsvg%3E"
)

func pictureURL(t *testing.T) string {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, 300, 120))
	for x := range 280 {
		y := 60 + int(40*math.Sin(float64(x)/20))
		for dy := range 6 {
			m.Set(x+10, y+dy, color.NRGBA{20, 40, 160, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
}

func TestSignedWithFields(t *testing.T) {
	f := func(id, kind string, part int, x, y, w float64) applications.ContractField {
		return applications.ContractField{ID: id, Party: "candidate", Kind: kind, Part: part, X: x, Y: y, Width: w, Height: 26}
	}
	fields := []applications.ContractField{f("s", "signature", 6, 78, 24, 160), f("typed", "signature", 1, 500, 40, 160), f("pic", "signature", 6, 406, 24, 160),
		f("d", "date", 7, 78, 24, 124), f("n", "date_signed", 7, 406, 24, 124), f("t", "text", 4, 78, 30, 160), f("c", "checkbox", 3, 600, 60, 26)}
	d := signedOffer()
	d.Offer.CandidateValues = map[string]string{"s": drawnURL, "typed": typedURL, "pic": pictureURL(t), "d": "2027-02-01", "c": "true",
		"t": "12 Long Street, Kraków, with more words than there is room for in this small box"}
	d.Offer.Body, d.Offer.Document = contractWords, &applications.OfferDocument{Source: applications.SourceTemplate, Body: contractWords, Fields: fields}
	pdf, err := Write(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "signed-filled", pdf)); n != 2 && n != 3 {
		t.Errorf("filled in contract: %d pages", n)
	}

	for i := range fields {
		fields[i].Part, fields[i].Y = i%3, 200+float64(i)*60
	}
	d.File, d.Offer.Body = uploaded(t), ""
	d.Offer.Document = &applications.OfferDocument{Source: applications.SourceUpload, File: &applications.ContractFile{ID: "f"}, Fields: fields}
	if pdf, err = Write(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "signed-upload", pdf)); n != 5 {
		t.Errorf("3 pages, a signature and an audit trail: %d pages", n)
	}
	d.Offer.Document.Fields = nil
	if pdf, err = Write(context.Background(), d); err != nil || len(check(t, "signed-upload-plain", pdf)) != 5 {
		t.Errorf("an upload without fields: %v", err)
	}
}
