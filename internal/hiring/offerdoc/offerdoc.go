// Package offerdoc writes offers as PDFs: a contract with its fields in place, and the signed offer with the signature
// and the audit trail that backs it.
package offerdoc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

// Write makes the PDF of a signed offer. An uploaded contract keeps its own pages, and the signature and the audit trail
// follow on theirs.
func Write(ctx context.Context, d *applications.DocumentData) ([]byte, error) {
	p := newPDF(d.Offer.Title)
	left, full := px(appPad), pageWidth-2*px(appPad)
	para := func(font string, size, height float64, text string) {
		p.SetFont(font, "", size)
		p.SetX(left)
		p.MultiCell(full, height, printable(text), "", "L", false)
	}
	var contract []byte
	if d.Offer.Document != nil {
		c := &applications.ContractData{Title: d.Offer.Title, Company: d.Company, CandidateName: d.CandidateName, Body: d.Offer.Body, File: d.File,
			Fields: d.Offer.Document.Fields, Values: d.Offer.CandidateValues, SignedName: d.Offer.SignedName, SignedAt: d.Offer.SignedAt}
		if d.File != nil {
			var err error
			if contract, err = onFile(ctx, c); err != nil {
				return nil, err
			}
			p.AddPage()
			p.SetY(px(appPad))
		} else {
			p.SetY(words(p, c))
		}
	} else {
		p.AddPage()
		p.SetY(px(appPad))
	}
	p.SetAutoPageBreak(true, px(appPad))
	p.SetTextColor(0, 0, 0)
	if d.Offer.Document == nil {
		para(fontStrong, 16, 22, d.Offer.Title)
		p.SetTextColor(90, 90, 90)
		para(fontText, 10, 14, fmt.Sprintf("%s  |  %s  |  %s", d.Company, d.JobTitle, d.CandidateName))
		p.SetTextColor(0, 0, 0)
		p.Ln(12)
		para(fontText, 11, 15.5, d.Offer.Body)
		p.Ln(8)
		if d.Offer.Compensation != "" {
			para(fontText, 11, 15.5, "Compensation: "+d.Offer.Compensation)
		}
		if d.Offer.StartDate != "" {
			para(fontText, 11, 15.5, "Start date: "+d.Offer.StartDate)
		}
	}

	if p.GetY()+90 > pageHeight-px(appPad) { // the signature stays in one piece
		p.AddPage()
		p.SetY(px(appPad))
	}
	p.Ln(16)
	para(fontStrong, 12, 20, "Signature")
	p.SetFont(fontItalic, "", 16)
	p.SetDrawColor(0, 0, 0)
	p.SetLineWidth(0.6)
	p.SetX(left)
	p.CellFormat(full, 28, printable(d.Offer.SignedName), "B", 1, "L", false, 0, "")
	p.Ln(2)
	para(fontText, 10, 14, "Signed electronically on "+stamp(d.Offer.SignedAt))
	if d.Offer.Document != nil { // in full: a box on the contract may have been too small
		for _, f := range d.Offer.Document.Fields {
			if v := d.Offer.CandidateValues[f.ID]; v != "" && f.Kind == "text" {
				para(fontText, 10, 14, "Filled in: "+v)
			}
		}
	}

	p.AddPage()
	p.SetY(px(appPad))
	para(fontStrong, 12, 22, "Audit trail")
	lines := []string{
		"Document SHA-256:   " + d.Offer.DocHash,
		"Consent text hash:  " + d.ConsentHash + " (" + applications.ConsentVersion + ")",
		"Filled in fields:   " + applications.AnswersHash(d.Offer.CandidateValues),
		"Signer IP address:  " + d.SignerIP,
		"Signer user agent:  " + d.SignerAgent,
		"",
	}
	for _, e := range d.Events {
		lines = append(lines, fmt.Sprintf("%s  %-9s %s", e.CreatedAt.UTC().Format("2006-01-02 15:04:05"), e.Type, e.IP))
	}
	para(fontMono, 7.5, 12, strings.Join(lines, "\n"))
	p.Ln(12)
	para(fontText, 9, 13, "Consent: "+applications.ConsentText)
	out, err := output(p)
	if err != nil || contract == nil {
		return out, err
	}
	return join(ctx, contract, out)
}

func join(ctx context.Context, first, second []byte) (out []byte, err error) {
	defer guarded(&err)
	var buf bytes.Buffer
	if err = api.MergeRaw(ctx, []io.ReadSeeker{bytes.NewReader(first), bytes.NewReader(second)}, &buf, false, settings()); err != nil {
		return nil, fmt.Errorf("offerdoc: add the signature to the contract: %w", err)
	}
	return buf.Bytes(), nil
}
