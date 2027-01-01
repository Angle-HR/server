package applications

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/rbac"
)

const offerTpl = "77777777-7777-4777-8777-777777777777"

// fakeOffers keeps one offer.
type fakeOffers struct {
	OfferStore
	offer *Offer
	tmpl  *OfferTemplate
	msg   *NewMessage
	wrote OfferTemplateInput
}

func (f *fakeOffers) CreateOffer(_ context.Context, _, _ string, o *Offer) error {
	f.offer = o
	return nil
}
func (f *fakeOffers) Offer(context.Context, string, string, string, string, time.Time) (*Offer, error) {
	if f.offer == nil {
		return nil, ErrNotFound
	}
	o := *f.offer
	return &o, nil
}
func (f *fakeOffers) SaveDraft(_ context.Context, _, _ string, o *Offer, _ int) error {
	f.offer = o
	return nil
}
func (f *fakeOffers) SendOffer(_ context.Context, _, _ string, o *Offer, _ string, m *NewMessage, _ time.Time) error {
	f.offer, f.msg = o, m
	return nil
}
func (f *fakeOffers) OfferTemplate(_ context.Context, _, actor, _ string) (*OfferTemplate, error) {
	if f.tmpl == nil || (f.tmpl.Visibility == VisibleToMe && f.tmpl.OwnerID != actor) {
		return nil, ErrNotFound
	}
	return f.tmpl, nil
}
func (f *fakeOffers) OfferTemplates(context.Context, string, string) ([]OfferTemplate, error) {
	return nil, nil
}
func (f *fakeOffers) CreateOfferTemplate(_ context.Context, _, actor string, in OfferTemplateInput) (*OfferTemplate, error) {
	f.wrote = in
	return &OfferTemplate{Name: in.Name, Body: in.Body, OwnerID: actor}, nil
}
func (f *fakeOffers) UpdateOfferTemplate(_ context.Context, _, actor, id string, in OfferTemplateInput) (*OfferTemplate, error) {
	f.wrote = in
	return &OfferTemplate{ID: id, Name: in.Name, Body: in.Body, OwnerID: actor}, nil
}

func offerSvc(t *testing.T) (*Service, *fakeOffers) {
	t.Helper()
	s, _, _ := mailSvc(t)
	f := &fakeOffers{}
	s.Contracts = f
	return s, f
}

func inTeam(_ context.Context, id string) (bool, error) { return id == owner || id == other, nil }

func aField(id string) ContractField {
	return ContractField{ID: id, Party: "candidate", Kind: "signature", Part: 1, X: 78, Y: 20.5, Width: 104, Height: 26}
}

func contract(body string, fields ...ContractField) *OfferDocument {
	return &OfferDocument{Source: SourceTemplate, Body: body, Fields: fields}
}

func ptr[T any](v T) *T { return &v }

func TestDraftWithoutAContract(t *testing.T) {
	s, f := offerSvc(t)
	o, err := s.CreateOffer(context.Background(), decider(), job, app, OfferInput{Title: "Engineer", Details: &OfferDetails{JobTitle: " Engineer ",
		ContractType: "full_time", StartDate: "2027-02-01", PayType: "annually", Amount: "39,000", Currency: "GBP"}}, inTeam)
	if err != nil {
		t.Fatal(err)
	}
	if o.Compensation != "GBP 39,000 a year" || o.StartDate != "2027-02-01" || o.Details.JobTitle != "Engineer" {
		t.Fatalf("terms = %q %q %+v", o.Compensation, o.StartDate, o.Details)
	}
	raw, _ := json.Marshal(o)
	if !strings.Contains(string(raw), `"document":null`) || !strings.Contains(string(raw), `"collaborator_ids":[]`) {
		t.Fatalf("draft = %s", raw)
	}
	// nothing to sign yet: it cannot go out, on its own or at once
	if _, err = s.SendOffer(context.Background(), decider(), job, app, o.ID, OfferSend{}); !isCode(err, apperror.CodeValidationError) || f.msg != nil {
		t.Fatalf("send = %v", err)
	}
	f.offer = nil
	if _, err = s.CreateOffer(context.Background(), decider(), job, app, OfferInput{Send: true}, inTeam); !isCode(err, apperror.CodeValidationError) || f.offer != nil {
		t.Fatalf("create and send = %v, saved %v", err, f.offer)
	}
}

func TestContractWords(t *testing.T) {
	s, f := offerSvc(t)
	ctx := context.Background()
	o, err := s.CreateOffer(ctx, decider(), job, app, OfferInput{Title: "Engineer"}, inTeam)
	if err != nil {
		t.Fatal(err)
	}
	words := "# CONTRACT\n\nBetween {{company_name}} of {{company_address}} and {{full_name}}, from {{start_date}}.\n\nSIGNATURE:\t"
	o, err = s.UpdateOffer(ctx, decider(), job, app, o.ID, OfferPatch{Body: ptr("ignored"), Document: contract(words, aField("f1"))}, inTeam)
	if err != nil {
		t.Fatal(err)
	}
	// known values are filled in; the others stay, and so do the paragraphs the fields hang from
	want := "# CONTRACT\n\nBetween Acme of {{company_address}} and Ada, from {{start_date}}.\n\nSIGNATURE:\t"
	if o.Body != want || o.Document.Body != want || len(o.Document.Fields) != 1 {
		t.Fatalf("body = %q", o.Body)
	}
	if _, err = s.SendOffer(ctx, decider(), job, app, o.ID, OfferSend{}); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("sent with a placeholder: %v", err)
	}
	// a start date fills what waited for it
	if o, err = s.UpdateOffer(ctx, decider(), job, app, o.ID, OfferPatch{StartDate: ptr("2027-02-01")}, inTeam); err != nil || !strings.Contains(o.Body, "from 1 February 2027") || o.Document.Body != o.Body {
		t.Fatalf("after the date = %+v, %v", o, err)
	}
	// taken off again
	if o, err = s.UpdateOffer(ctx, decider(), job, app, o.ID, OfferPatch{Body: ptr(""), ClearDocument: true}, inTeam); err != nil || o.Document != nil || o.Body != "" {
		t.Fatalf("cleared = %+v, %v", o, err)
	}
	_ = f
}

func TestContractIsChecked(t *testing.T) {
	bad := func(change func(*ContractField)) *OfferDocument {
		f := aField("f1")
		change(&f)
		return contract("words", f)
	}
	const known = "77777777-7777-4777-8777-777777777777"
	find := func(id string) (*ContractFile, error) {
		if id != known {
			return nil, ErrNotFound
		}
		return &ContractFile{ID: known, Filename: "Contract.docx", SHA256: "abc"}, nil
	}
	many := make([]ContractField, MaxContractFields+1)
	for name, d := range map[string]*OfferDocument{
		"source":     {Source: "fax", Body: "words"},
		"no file":    {Source: SourceUpload},
		"other file": {Source: SourceUpload, File: &ContractFile{ID: job}},
		"file+words": {Source: SourceUpload, Body: "words", File: &ContractFile{ID: known}},
		"template":   {Source: SourceTemplate, TemplateID: "ct-1"},
		"nul":        contract("a\x00b"),
		"too long":   contract(strings.Repeat("a", MaxOfferBody+1)),
		"party":      bad(func(f *ContractField) { f.Party = "witness" }),
		"kind":       bad(func(f *ContractField) { f.Kind = "stamp" }),
		"no id":      bad(func(f *ContractField) { f.ID = "" }),
		"same id":    contract("words", aField("f1"), aField("f1")),
		"part":       bad(func(f *ContractField) { f.Part = -1 }),
		"width":      bad(func(f *ContractField) { f.Width = 0 }),
		"far away":   bad(func(f *ContractField) { f.X = 1e9 }),
		"too many":   contract("words", many...),
		"nul in id":  bad(func(f *ContractField) { f.ID = "a\x00" }),
		"file early": {Source: SourceTemplate, File: &ContractFile{ID: "x"}},
	} {
		if err := (&Offer{}).setDocument(d, nil, find); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var o Offer
	if err := o.setDocument(&OfferDocument{Source: SourceUpload, File: &ContractFile{ID: known, Filename: "Else.pdf", URL: "https://elsewhere.test"}}, nil, find); err != nil ||
		o.Document.File.Filename != "Contract.docx" || o.Document.File.URL != "" || o.Document.File.SHA256 != "abc" {
		t.Errorf("only the id of a file is taken: %+v %v", o.Document, err)
	}
	if err := o.sendable(); err != nil {
		t.Errorf("a contract from a file has no words of its own, and can be sent: %v", err)
	}
	for name, d := range map[string]OfferDetails{"type": {ContractType: "gig"}, "pay": {PayType: "weekly"}, "currency": {Currency: "£"},
		"date": {StartDate: "1 May"}, "order": {StartDate: "2027-02-01", EndDate: "2027-01-01"}, "long": {JobTitle: strings.Repeat("a", 201)}} {
		if _, err := cleanDetails(&d); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("details %s: %v", name, err)
		}
	}
}

func TestCollaborators(t *testing.T) {
	ctx := context.Background()
	stranger := "88888888-8888-4888-8888-888888888888"
	got, err := cleanCollaborators(ctx, []string{owner, strings.ToUpper(other), owner}, nil, inTeam)
	if err != nil || strings.Join(got, ",") != owner+","+other {
		t.Fatalf("%v %v", got, err)
	}
	if _, err = cleanCollaborators(ctx, []string{stranger}, nil, inTeam); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("stranger = %v", err)
	}
	if _, err = cleanCollaborators(ctx, []string{stranger}, []string{stranger}, inTeam); err != nil {
		t.Fatalf("one who has since left = %v", err)
	}
	if _, err = cleanCollaborators(ctx, []string{"bob"}, nil, inTeam); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("not an id = %v", err)
	}
}

func TestOfferEmail(t *testing.T) {
	ctx := context.Background()
	send := func(t *testing.T, email *MessageInput) (*NewMessage, *Offer, error) {
		s, f := offerSvc(t)
		o, err := s.CreateOffer(ctx, decider(), job, app, OfferInput{Title: "Engineer", Body: "Welcome"}, inTeam)
		if err != nil {
			t.Fatal(err)
		}
		if email != nil {
			email.Body = strings.ReplaceAll(email.Body, "OFFER", o.ID)
		}
		o, err = s.SendOffer(ctx, decider(), job, app, o.ID, OfferSend{Email: email})
		return f.msg, o, err
	}
	// the web app only knows the offer's id: its address becomes the real link, which only the sender can write
	m, o, err := send(t, &MessageInput{Subject: "OFFER LETTER", Body: "Dear {{first_name}},\n\nhttps://app.test/offers/OFFER\n\nAnswer by {{offer_deadline}}."})
	if err != nil {
		t.Fatal(err)
	}
	want := "Dear Ada,\n\n{{offer_link}}\n\nAnswer by " + o.ExpiresAt.Format("2 January 2006") + "."
	if m.Subject != "OFFER LETTER" || m.Body != want || m.ReplyTo != "jobs@acme.test" || m.Secret == "" || strings.Contains(m.Body, m.Secret) {
		t.Fatalf("message = %+v", m)
	}
	if o.SentTo != "ada@example.com" {
		t.Fatalf("sent to %q", o.SentTo)
	}
	if m, _, err = send(t, &MessageInput{Subject: "S", Body: "Read {{offer_link}}."}); err != nil || m.Body != "Read {{offer_link}}." {
		t.Fatalf("placeholder = %+v, %v", m, err)
	}
	if m, _, err = send(t, &MessageInput{Subject: "S", Body: "Good news."}); err != nil || m.Body != "Good news.\n\n{{offer_link}}" {
		t.Fatalf("no link = %+v, %v", m, err)
	}
	if m, _, err = send(t, nil); err != nil || !strings.Contains(m.Body, "{{offer_link}}") || m.Subject != "Your offer for Engineer" {
		t.Fatalf("standard = %+v, %v", m, err)
	}
	later := time.Now().Add(time.Hour)
	for name, e := range map[string]*MessageInput{"link in subject": {Subject: "{{offer_link}}", Body: "b"}, "empty": {Subject: "S"},
		"scheduled": {Subject: "S", Body: "b", ScheduleAt: &later}, "unknown": {Subject: "S", Body: "{{password}}"}} {
		if m, _, err = send(t, e); !isCode(err, apperror.CodeValidationError) || m != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// other emails do not get the offer's placeholders
	s, _ := offerSvc(t)
	if _, err = s.SendMessage(ctx, decider(), job, app, MessageInput{Subject: "S", Body: "{{offer_link}}"}); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("link in another email = %v", err)
	}
}

func TestTermsHash(t *testing.T) {
	hash := func(o Offer) string {
		h, err := o.TermsHash()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	plain := Offer{Title: "T", Body: "B", Compensation: "£1", StartDate: "2027-01-01"}
	if hash(plain) != OfferDocHash("T", "B", "£1", "2027-01-01") {
		t.Fatal("offers already sent would no longer match")
	}
	with := plain
	with.Document, with.Details = contract("B", aField("f1")), &OfferDetails{EndDate: "2028-01-01"}
	moved, other := with, with
	f := aField("f1")
	f.X++
	moved.Document = contract("B", f)
	other.Details = &OfferDetails{EndDate: "2029-01-01"}
	if h := hash(with); h == hash(plain) || h == hash(moved) || h == hash(other) || h != hash(with) {
		t.Fatal("hash ignores a change")
	}
}

func TestOfferOfWordsAloneReadsAsAContract(t *testing.T) {
	raw, err := json.Marshal(Offer{Body: "Welcome"})
	if err != nil || !strings.Contains(string(raw), `"document":{"source":"template","template_id":"","body":"Welcome","file":null,"fields":[]}`) {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestOfferTemplateVisibility(t *testing.T) {
	s, f := offerSvc(t)
	ctx := context.Background()
	manager := caller(owner, rbac.JobViewAll, rbac.JobManageAny)
	// what the web app fills in itself may be in a template
	if _, err := s.CreateOfferTemplate(ctx, manager, OfferTemplateInput{Name: "Mine", Body: "{{company_address}} {{contract_type}}", Visibility: ptr(VisibleToMe)}); err != nil || *f.wrote.Visibility != VisibleToMe {
		t.Fatalf("create = %+v, %v", f.wrote, err)
	}
	if _, err := s.CreateOfferTemplate(ctx, manager, OfferTemplateInput{Name: "N", Body: "B", Visibility: ptr("team")}); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("visibility = %v", err)
	}
	f.tmpl = &OfferTemplate{ID: offerTpl, Visibility: VisibleToEveryone, OwnerID: other, Body: "Hi"}
	if _, err := s.UpdateOfferTemplate(ctx, manager, offerTpl, OfferTemplateInput{Name: "N", Body: "B", Visibility: ptr(VisibleToMe)}); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("taking a template from the team = %v", err)
	}
	f.tmpl.Visibility = VisibleToMe
	if _, err := s.CreateOffer(ctx, manager, job, app, OfferInput{TemplateID: offerTpl}, inTeam); !isCode(err, apperror.CodeValidationError) {
		t.Fatalf("offer from somebody else's template = %v", err)
	}
}
