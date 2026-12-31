package applications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Angle-HR/server/pkg/formschema"
)

// Limits of an offer's contract.
const (
	MaxContractFields = 200
	MaxCollaborators  = 20
	maxFieldID        = 100
	maxDetail         = 200
	maxAmount         = 40
	// maxPart is more paragraphs than MaxOfferBody can hold.
	maxPart = MaxOfferBody
	// maxOffset bounds where a field is and its size, in units of a page 800 wide. It hangs from a paragraph, which can
	// be long, so its y can be more than a page.
	maxOffset = 100000
)

// Where a contract comes from.
const (
	SourceTemplate = "template"
	SourceUpload   = "upload"
)

var (
	contractSources = []string{SourceTemplate, SourceUpload}
	fieldParties    = []string{"candidate", "company"}
	fieldKinds      = []string{"signature", "date", "text", "full_name", "date_signed", "checkbox", "company"}
	contractTypes   = []string{"full_time", "part_time", "freelance"}
	payPeriods      = map[string]string{"hourly": "an hour", "monthly": "a month", "annually": "a year"}
	currencyRe      = regexp.MustCompile(`^[A-Z]{3}$`)
)

// OfferDetails are the terms of an offer as they were entered.
type OfferDetails struct {
	JobTitle   string `json:"job_title"`
	Department string `json:"department"`
	// ContractType is full_time, part_time or freelance.
	ContractType string `json:"contract_type"`
	// StartDate and EndDate are YYYY-MM-DD, or empty.
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	// PayType is hourly, monthly or annually.
	PayType string `json:"pay_type"`
	// Amount is as it was typed: 39,000.
	Amount string `json:"amount"`
	// Currency is a three-letter code.
	Currency string `json:"currency"`
}

// ContractField is a field on a contract. It hangs from a paragraph of the words, or a page of an uploaded file, so it
// moves with the text above it.
type ContractField struct {
	ID string `json:"id"`
	// Party is who fills it in: candidate or company.
	Party string `json:"party"`
	// Kind is signature, date, text, full_name, date_signed, checkbox or company.
	Kind string `json:"kind"`
	// Part is the paragraph or page it hangs from, by position from 0.
	Part int `json:"part"`
	// X and Y are from the part's top left, on a page 800 wide.
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// ContractFile is an uploaded contract, as a PDF whatever was uploaded. Of one that is sent back only the id is read.
type ContractFile struct {
	ID string `json:"id"`
	// Filename is the name it was uploaded with: Contract.docx.
	Filename string `json:"filename"`
	// ContentType, SizeBytes and SHA256 are of the PDF.
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
	// URL is a link to the PDF that works for an hour.
	URL string `json:"url"`
}

// OfferDocument is the contract of an offer: its words, and the fields put on them.
type OfferDocument struct {
	// Source is template, for words, or upload, for a file.
	Source string `json:"source"`
	// TemplateID is the offer template it was made from, or empty.
	TemplateID string `json:"template_id"`
	// Body is the words: `# ` and `## ` start headings, blank lines part paragraphs.
	Body   string          `json:"body"`
	File   *ContractFile   `json:"file"`
	Fields []ContractField `json:"fields"`
}

// MarshalJSON shows an offer of words alone, as they were made before contracts, as a contract without fields.
func (o Offer) MarshalJSON() ([]byte, error) {
	type plain Offer
	if o.Document == nil && strings.TrimSpace(o.Body) != "" {
		o.Document = &OfferDocument{Source: SourceTemplate, TemplateID: o.TemplateID, Body: o.Body, Fields: []ContractField{}}
	}
	if o.CollaboratorIDs == nil {
		o.CollaboratorIDs = []string{}
	}
	return json.Marshal(plain(o))
}

// setDocument checks a contract and puts it on the offer, whose words become the contract's. Placeholders that have a
// value are filled in; the others stay to be seen, and stop the offer from being sent.
// find looks up a file uploaded to the offer.
func (o *Offer) setDocument(in *OfferDocument, vals map[string]string, find func(id string) (*ContractFile, error)) error {
	d := *in
	switch {
	case !contains(contractSources, d.Source):
		return invalid("document.source", "choose from "+strings.Join(contractSources, ", "))
	case d.Source == SourceTemplate && d.File != nil:
		return invalid("document.file", "a contract is words or a file, not both")
	case d.Source == SourceUpload:
		if d.File == nil {
			return invalid("document.file", "upload the file first")
		}
		if d.Body != "" || d.TemplateID != "" {
			return invalid("document.body", "a contract is words or a file, not both")
		}
		f, err := find(d.File.ID)
		if errors.Is(err, ErrNotFound) {
			return invalid("document.file", "unknown file; upload it again")
		}
		if err != nil {
			return err
		}
		d.File = f
	}
	if d.TemplateID != "" && !formschema.IsUUID(d.TemplateID) {
		return invalid("document.template_id", "unknown template")
	}
	known := map[string]string{}
	for k, v := range vals {
		if v != "" {
			known[k] = v
		}
	}
	// Not trimmed: the fields hang from the paragraphs by position, and people are still typing.
	d.Body = renderOffer(strings.ReplaceAll(d.Body, "\r\n", "\n"), known)
	if err := plainText("document.body", d.Body, MaxOfferBody, true); err != nil {
		return err
	}
	fields, err := cleanFields(d.Fields)
	if err != nil {
		return err
	}
	d.Fields = fields
	o.Document, o.Body, o.TemplateID = &d, d.Body, d.TemplateID
	return nil
}

func cleanFields(in []ContractField) ([]ContractField, error) {
	if len(in) > MaxContractFields {
		return nil, invalid("document.fields", fmt.Sprintf("a contract can have at most %d fields", MaxContractFields))
	}
	seen := map[string]bool{}
	for i, f := range in {
		at := fmt.Sprintf("document.fields[%d]", i)
		if err := plainText(at+".id", f.ID, maxFieldID, false); err != nil {
			return nil, err
		}
		if f.ID == "" || seen[f.ID] {
			return nil, invalid(at+".id", "every field needs an id of its own")
		}
		seen[f.ID] = true
		if !contains(fieldParties, f.Party) {
			return nil, invalid(at+".party", "choose from "+strings.Join(fieldParties, ", "))
		}
		if !contains(fieldKinds, f.Kind) {
			return nil, invalid(at+".kind", "choose from "+strings.Join(fieldKinds, ", "))
		}
		if f.Part < 0 || f.Part > maxPart {
			return nil, invalid(at+".part", "there is no such part")
		}
		if math.Abs(f.X) > maxOffset || math.Abs(f.Y) > maxOffset || f.Width <= 0 || f.Width > maxOffset || f.Height <= 0 || f.Height > maxOffset {
			return nil, invalid(at, "the field is not on the page")
		}
	}
	return append([]ContractField{}, in...), nil
}

// plainText refuses text that is too long or holds control characters, which the database cannot keep.
func plainText(field, v string, max int, lines bool) error {
	if utf8.RuneCountInString(v) > max {
		return invalid(field, fmt.Sprintf("keep this under %d characters", max+1))
	}
	if strings.ContainsFunc(v, func(r rune) bool { return (r < 0x20 && (!lines || (r != '\n' && r != '\t'))) || r == 0x7f }) {
		return invalid(field, "this has characters that cannot be used")
	}
	return nil
}

func cleanDetails(in *OfferDetails) (*OfferDetails, error) {
	d := *in
	for _, f := range []struct {
		name string
		v    *string
		max  int
	}{{"job_title", &d.JobTitle, maxDetail}, {"department", &d.Department, maxDetail}, {"amount", &d.Amount, maxAmount}} {
		*f.v = strings.Join(strings.Fields(*f.v), " ")
		if err := plainText("details."+f.name, *f.v, f.max, false); err != nil {
			return nil, err
		}
	}
	if d.ContractType != "" && !contains(contractTypes, d.ContractType) {
		return nil, invalid("details.contract_type", "choose from "+strings.Join(contractTypes, ", "))
	}
	if d.PayType != "" && payPeriods[d.PayType] == "" {
		return nil, invalid("details.pay_type", "choose from hourly, monthly, annually")
	}
	if d.Currency != "" && !currencyRe.MatchString(d.Currency) {
		return nil, invalid("details.currency", "use a three-letter code, such as GBP")
	}
	var err error
	if d.StartDate, err = cleanStartDate("details.start_date", d.StartDate); err != nil {
		return nil, err
	}
	if d.EndDate, err = cleanStartDate("details.end_date", d.EndDate); err != nil {
		return nil, err
	}
	if d.StartDate != "" && d.EndDate != "" && d.EndDate < d.StartDate {
		return nil, invalid("details.end_date", "the end date is before the start date")
	}
	return &d, nil
}

// payText is the pay in one line: GBP 39,000 a year.
func (d *OfferDetails) payText() string {
	if d.Amount == "" {
		return ""
	}
	return strings.Join(strings.Fields(d.Currency+" "+d.Amount+" "+payPeriods[d.PayType]), " ")
}

// cleanCollaborators checks who works on an offer. Only those who are new are looked up, so that somebody who has since
// left does not stop the others from being changed.
func cleanCollaborators(ctx context.Context, ids, now []string, inCompany InCompany) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		if !formschema.IsUUID(id) {
			return nil, invalid("collaborator_ids", "unknown person")
		}
		if id = strings.ToLower(id); !contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) > MaxCollaborators {
		return nil, invalid("collaborator_ids", fmt.Sprintf("an offer can have at most %d people on it", MaxCollaborators))
	}
	for _, id := range out {
		if contains(now, id) {
			continue
		}
		ok, err := inCompany(ctx, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, invalid("collaborator_ids", "choose people of your company")
		}
	}
	return out, nil
}

// sendable refuses an offer without words, or with a placeholder nobody filled in.
func (o *Offer) sendable() error {
	if o.Document != nil && o.Document.Source == SourceUpload {
		// The candidate's page cannot show the file yet, and nobody should sign what they cannot read.
		return invalid("document", "a contract from a file cannot be sent yet; use a template to send one")
	}
	if strings.TrimSpace(o.Body) == "" {
		return invalid("body", "set up the contract before sending it")
	}
	for _, text := range []string{o.Title, o.Body} {
		if m := placeholderRe.FindString(text); m != "" {
			return invalid("body", "fill in "+m+" before sending it")
		}
	}
	return nil
}

// offerLink is the placeholder the sender turns into the candidate's link (outbox.MessageArgs).
const offerLink = "{{offer_link}}"

// offerMessage is the email that carries an offer's link. Written by a person, it is rendered as any other; the link is
// {{offer_link}} or the address of the offer by its id, which is all the web app knows: only the email ever holds the
// real one. An email that has neither gets the link at its end, as without it the candidate cannot answer.
func (s *Service) offerMessage(ctx context.Context, c Caller, st *ChangeState, o *Offer, in *MessageInput) (*NewMessage, error) {
	msg := &NewMessage{JobID: o.JobID, AppID: o.ApplicationID, SenderID: c.UserID, Company: st.Company, JobTitle: st.JobTitle, Status: MsgQueued}
	until := o.ExpiresAt.Format("2 January 2006")
	if in == nil {
		msg.Subject = "Your offer for " + st.JobTitle
		msg.Body = fmt.Sprintf("Hi %s,\n\nGood news: %s would like to offer you the %s role. You can read the offer and answer it here until %s:\n\n%s\n\nIf you were not expecting this email, you can ignore it.",
			st.Name, st.Company, st.JobTitle, until, offerLink)
		if m, err := s.messages(); err == nil {
			msg.ReplyTo, _ = m.ReplyTo(ctx, c.OrgID)
		}
		return msg, nil
	}
	if in.ScheduleAt != nil {
		return nil, invalid("email.schedule_at", "an offer is sent now, not later")
	}
	ids, err := cleanAttachmentIDs(in.AttachmentIDs)
	if err != nil {
		return nil, err
	}
	mail := *in
	byID := regexp.MustCompile(`(?i)https?://[^\s/]+(?:/[^\s/]+)*/offers/` + regexp.QuoteMeta(o.ID))
	mail.Body = byID.ReplaceAllString(mail.Body, offerLink)
	p, reply, err := s.compose(ctx, c, st, mail, map[string]string{"offer_link": offerLink, "offer_deadline": until})
	if err != nil {
		return nil, err
	}
	if strings.Contains(p.Subject, offerLink) {
		return nil, invalid("email.subject", "the link goes in the message, not the subject")
	}
	if !strings.Contains(p.Body, offerLink) {
		p.Body += "\n\n" + offerLink
	}
	msg.TemplateID, msg.Subject, msg.Body, msg.ReplyTo, msg.AttachmentIDs = mail.TemplateID, p.Subject, p.Body, reply, ids
	return msg, nil
}
