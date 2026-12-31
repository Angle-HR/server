package offerdoc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	pdf, err := Write(signedOffer())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(check(t, "signed-letter", pdf)); n != 2 {
		t.Errorf("letter and audit trail: %d pages", n)
	}
	d := signedOffer()
	d.Offer.Body, d.Offer.Document = contractWords, &applications.OfferDocument{Source: applications.SourceTemplate, Body: contractWords, Fields: contractFields()}
	if pdf, err = Write(d); err != nil {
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
