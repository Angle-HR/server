package applications

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/platform/blob"
	"github.com/Angle-HR/server/pkg/rbac"
)

// Limits of offers.
const (
	MaxOfferTitle     = 200
	MaxOfferBody      = 30000
	MaxOfferCompens   = 200
	MaxOfferTemplates = 30
	DefaultOfferDays  = 7
	MaxOfferDays      = 30
	MaxDeclineReason  = 1000
	MaxSignedName     = 100
)

// Offer statuses.
const (
	OfferDraft     = "draft"
	OfferSent      = "sent"
	OfferViewed    = "viewed"
	OfferSigned    = "signed"
	OfferDeclined  = "declined"
	OfferExpired   = "expired"
	OfferWithdrawn = "withdrawn"
)

// Audit events of an offer.
const (
	OfferEvCreated   = "created"
	OfferEvEdited    = "edited"
	OfferEvSent      = "sent"
	OfferEvViewed    = "viewed"
	OfferEvSigned    = "signed"
	OfferEvDeclined  = "declined"
	OfferEvExpired   = "expired"
	OfferEvWithdrawn = "withdrawn"
)

// ConsentVersion and ConsentText are what a candidate agrees to by signing. The text's hash is in the audit trail.
const (
	ConsentVersion = "2026-11-v1"
	ConsentText    = "I have read this offer. I agree that typing my full name below is my electronic signature and that it has the same effect as a handwritten signature."
)

// Errors of offers.
var (
	// ErrOfferLive: the application already has an offer that is not over.
	ErrOfferLive = errors.New("applications: the application already has a live offer")
	// ErrOfferClosed: the offer was signed, declined, withdrawn or has expired.
	ErrOfferClosed = errors.New("applications: the offer is closed")
	// ErrOfferNotDraft: only a draft can be edited.
	ErrOfferNotDraft = errors.New("applications: only a draft offer can be edited")
	// ErrOfferUnavailable: the candidate can no longer accept (the application was decided or withdrawn meanwhile).
	ErrOfferUnavailable = errors.New("applications: the offer is no longer available")
	// ErrNoOffers: the service has no offer store.
	ErrNoOffers = errors.New("applications: offers are not available")
)

// Offer is an offer to a candidate, as the company sees it.
type Offer struct {
	ID            string     `json:"id"`
	JobID         string     `json:"job_id"`
	ApplicationID string     `json:"application_id"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	Compensation  string     `json:"compensation"`
	StartDate     string     `json:"start_date,omitempty"`
	Status        string     `json:"status"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	ViewedAt      *time.Time `json:"viewed_at,omitempty"`
	SignedAt      *time.Time `json:"signed_at,omitempty"`
	DeclinedAt    *time.Time `json:"declined_at,omitempty"`
	DeclineReason string     `json:"decline_reason,omitempty"`
	// DeclineMessage is what the candidate wrote beside the reason.
	DeclineMessage string `json:"decline_message,omitempty"`
	SignedName     string `json:"signed_name,omitempty"`
	// Details are the terms as they were entered. Left out for an offer made without them.
	Details *OfferDetails `json:"details,omitempty"`
	// Document is the contract, or null until it is set up. An offer of words alone shows them as one without fields.
	Document *OfferDocument `json:"document"`
	// CollaboratorIDs are the people working on the offer. It gives them no access.
	CollaboratorIDs []string `json:"collaborator_ids"`
	// CandidateValues are what the candidate put in the contract's fields, by field id: words, a date, true, or a
	// signature as an image's data URL.
	CandidateValues map[string]string `json:"candidate_values,omitempty"`
	// SentTo is the address the offer was last sent to.
	SentTo string `json:"sent_to,omitempty"`
	// HasDocument is true once the signed document exists.
	HasDocument bool      `json:"has_document"`
	CreatedBy   string    `json:"created_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Internal fields.
	Sequence   int    `json:"-"`
	DocHash    string `json:"-"`
	PDFKey     string `json:"-"`
	TemplateID string `json:"-"`
}

// OfferTemplate is a reusable offer letter.
type OfferTemplate struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Body string `json:"body"`
	// Visibility is VisibleToMe or VisibleToEveryone.
	Visibility string `json:"visibility"`
	// OwnerID is who made it, and OwnerName their name when it is known.
	OwnerID   string `json:"owner_id,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	// Uses is how many offers made from it were sent, and LastUsedAt when the last one was.
	Uses       int        `json:"uses"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// OfferTemplateInput is what a person saves as an offer template.
type OfferTemplateInput struct {
	Name, Body string
	// Visibility, when nil, is left as it is; a new template is then for everyone.
	Visibility *string
}

// OfferEvent is one entry of an offer's audit trail.
type OfferEvent struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	ActorID   string          `json:"actor_id,omitempty"`
	IP        string          `json:"ip,omitempty"`
	UserAgent string          `json:"user_agent,omitempty"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}

// PublicOffer is what the candidate sees through their link.
type PublicOffer struct {
	Status        string     `json:"status"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	Company       string     `json:"company"`
	JobTitle      string     `json:"job_title"`
	CandidateName string     `json:"candidate_name"`
	Compensation  string     `json:"compensation,omitempty"`
	StartDate     string     `json:"start_date,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	SignedAt      *time.Time `json:"signed_at,omitempty"`
	SignedName    string     `json:"signed_name,omitempty"`
	// CanRespond is true while the candidate can sign or decline.
	CanRespond  bool   `json:"can_respond"`
	ConsentText string `json:"consent_text"`
	// HasDocument is true once the signed document exists.
	HasDocument bool `json:"has_document"`
	// Document is the contract, or null for an offer of words alone.
	Document *OfferDocument `json:"document"`
	// Party is whose link it is: candidate.
	Party string `json:"party"`
	// SignerName is who signs with the link.
	SignerName string `json:"signer_name"`
	// Names are who signs for each side, and SignedOn when they did: by candidate and company.
	Names    map[string]string    `json:"names"`
	SignedOn map[string]time.Time `json:"signed_on"`
	// Values are what was put in the contract's fields, by field id.
	Values map[string]string `json:"values"`

	// OfferID is internal.
	OfferID string `json:"-"`
}

// sides fills in who signs, and when they did.
func (p *PublicOffer) sides() {
	p.Party, p.SignerName = "candidate", p.CandidateName
	p.Names, p.SignedOn = map[string]string{"candidate": p.CandidateName}, map[string]time.Time{}
	if p.SignedAt != nil {
		p.SignedOn["candidate"] = *p.SignedAt
	}
	if p.Values == nil {
		p.Values = map[string]string{}
	}
}

// Meta is who acted and from where, for the audit trail.
type Meta struct{ IP, UserAgent string }

// OfferRef locates an offer by its token without touching it.
type OfferRef struct {
	OfferID, JobID, AppID string
	Status                string
}

// SignRecord is everything the store writes when an offer is signed.
type SignRecord struct {
	TokenHash       string
	Name            string
	Now             time.Time
	Meta            Meta
	ConsentHash     string
	RetentionMonths int
	// Values are what they put in the contract's fields, checked against the terms with TermsHash.
	Values    map[string]string
	TermsHash string
	// Confirmation is the message that tells the candidate their signature was recorded.
	Confirmation *NewMessage
}

// OfferStore keeps offers. A template that is somebody else's own does not exist for actorID: it is not listed, read,
// changed or deleted.
type OfferStore interface {
	OfferTemplates(ctx context.Context, tenantID, actorID string) ([]OfferTemplate, error)
	OfferTemplate(ctx context.Context, tenantID, actorID, id string) (*OfferTemplate, error)
	CreateOfferTemplate(ctx context.Context, tenantID, actorID string, in OfferTemplateInput) (*OfferTemplate, error)
	UpdateOfferTemplate(ctx context.Context, tenantID, actorID, id string, in OfferTemplateInput) (*OfferTemplate, error)
	DeleteOfferTemplate(ctx context.Context, tenantID, actorID, id string) error

	Offers(ctx context.Context, tenantID, jobID, appID string, now time.Time) ([]Offer, error)
	Offer(ctx context.Context, tenantID, jobID, appID, id string, now time.Time) (*Offer, error)
	// CreateOffer saves a draft; ErrOfferLive when the application has a live offer.
	CreateOffer(ctx context.Context, tenantID, actorID string, o *Offer) error
	// SaveDraft replaces a draft that is still at prevSeq (ErrStale otherwise); ErrOfferNotDraft for any other status.
	SaveDraft(ctx context.Context, tenantID, actorID string, o *Offer, prevSeq int) error
	// DeleteDraft removes a draft and returns the keys of the files uploaded to it; ErrOfferNotDraft for any other status.
	DeleteDraft(ctx context.Context, tenantID, jobID, appID, id string) ([]string, error)
	// RoomForOfferFile returns ErrTooManyFiles when an offer already has MaxOfferFiles.
	RoomForOfferFile(ctx context.Context, tenantID, offerID string) error
	// AddOfferFile saves a file uploaded to a draft (ErrOfferNotDraft otherwise). ErrTooManyFiles when it has MaxOfferFiles.
	AddOfferFile(ctx context.Context, tenantID, jobID, appID, offerID, actorID string, f *ContractFile, pages int, key string) error
	// OfferFile is a file uploaded to an offer.
	OfferFile(ctx context.Context, tenantID, offerID, id string) (*ContractFile, error)
	// ForgetOfferFiles removes the rows of files whose objects are gone.
	ForgetOfferFiles(ctx context.Context, tenantID string, keys []string) error
	// SendOffer makes the offer sent with a new link (replacing any earlier one), writes the message that carries
	// the link, and the audit entry. Allowed from draft, sent and viewed.
	SendOffer(ctx context.Context, tenantID, actorID string, o *Offer, tokenHash string, msg *NewMessage, now time.Time) error
	WithdrawOffer(ctx context.Context, tenantID, actorID, jobID, appID, id string, now time.Time) error
	OfferEvents(ctx context.Context, tenantID, jobID, appID, id string) ([]OfferEvent, error)

	OfferByToken(ctx context.Context, tenantID, tokenHash string) (*OfferRef, error)
	// TenantByOfferToken finds the company an offer link belongs to from the hash of its secret.
	TenantByOfferToken(ctx context.Context, tokenHash string) (string, error)
	// ViewOffer returns what the candidate sees and records the first view and every one in the audit trail.
	ViewOffer(ctx context.Context, tenantID, tokenHash string, m Meta, now time.Time) (*PublicOffer, error)
	// SignOffer records the signature and, in the same transaction, hires the candidate.
	SignOffer(ctx context.Context, tenantID string, r *SignRecord) (*Offer, error)
	DeclineOffer(ctx context.Context, tenantID, tokenHash, reason, message string, m Meta, now time.Time) error
	// DocumentData loads a signed offer with its audit trail, to write the document.
	DocumentData(ctx context.Context, tenantID, offerID string) (*DocumentData, error)
	SetOfferDocument(ctx context.Context, tenantID, offerID, key string) error
}

// DocumentData is what the signed document is made from.
type DocumentData struct {
	Offer         Offer
	Company       string
	JobTitle      string
	CandidateName string
	Events        []OfferEvent
	ConsentHash   string
	SignerIP      string
	SignerAgent   string
	// File is the uploaded contract, when it is one.
	File []byte
}

// DocWriter turns signed offer data into a PDF.
type DocWriter func(ctx context.Context, d *DocumentData) ([]byte, error)

// OfferDocs stores signed documents and links to them. blob.BlobStore implements it.
type OfferDocs interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	PresignGet(ctx context.Context, key string, opts blob.GetOptions) (string, error)
	Delete(ctx context.Context, key string) error
}

func (s *Service) offers() (OfferStore, error) {
	if s.Contracts == nil {
		return nil, ErrNoOffers
	}
	return s.Contracts, nil
}

// ---- tokens and hashing ----

var (
	tokenRe       = regexp.MustCompile(`^([a-z]{2,8})\.([A-Za-z0-9_-]{43})$`)
	legacyTokenRe = regexp.MustCompile(`^([a-z]{2,8})\.([0-9a-f-]{36})\.([A-Za-z0-9_-]{43})$`)
)

// NewOfferToken makes a link token: the region (so the public link finds its database) and a 256 bit secret. The
// company is not in the link: it is found from the hash of the secret. Only that hash is ever stored.
func NewOfferToken(region string) (token, secretHash string, err error) {
	var b [32]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("applications: offer token: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(b[:])
	return region + "." + secret, HashSecret(secret), nil
}

// HashSecret is the SHA-256 of a token's secret, in hex.
func HashSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// ParseOfferToken splits a link token. tenantID is empty for a token without the company in it, which is found from
// the hash (Service.OfferTenant); links sent before that carried it. ok is false for anything not shaped like a token.
func ParseOfferToken(token string) (region, tenantID, secretHash string, ok bool) {
	if m := tokenRe.FindStringSubmatch(token); m != nil {
		return m[1], "", HashSecret(m[2]), true
	}
	if m := legacyTokenRe.FindStringSubmatch(token); m != nil && formschema.IsUUID(m[2]) {
		return m[1], m[2], HashSecret(m[3]), true
	}
	return "", "", "", false
}

// OfferDocHash is the SHA-256 of the terms of an offer. A signature is over this hash.
func OfferDocHash(title, body, compensation, startDate string) string {
	h := sha256.New()
	for _, part := range []string{title, body, compensation, startDate} {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TermsHash is the hash of everything the candidate signs: OfferDocHash, and with a contract or details those too.
func (o *Offer) TermsHash() (string, error) {
	words := OfferDocHash(o.Title, o.Body, o.Compensation, o.StartDate)
	if o.Document == nil && o.Details == nil {
		return words, nil
	}
	raw, err := json.Marshal(struct {
		Words    string         `json:"words"`
		Details  *OfferDetails  `json:"details"`
		Document *OfferDocument `json:"document"`
	}{words, o.Details, o.Document})
	if err != nil {
		return "", fmt.Errorf("applications: hash the offer: %w", err)
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

// ConsentHash is the SHA-256 of the consent text with its version.
func ConsentHash() string {
	h := sha256.Sum256([]byte(ConsentVersion + "\n" + ConsentText))
	return hex.EncodeToString(h[:])
}

// ---- placeholders ----

// OfferPlaceholders may be used in an offer letter or template. The service knows the value of all but the last two,
// which the web app fills in when a template is picked.
var OfferPlaceholders = []string{"candidate_name", "full_name", "job_title", "company", "company_name", "sender_name", "start_date",
	"compensation", "contract_type", "company_address"}

func checkOfferPlaceholders(field, text string) error {
	for _, m := range placeholderRe.FindAllStringSubmatch(text, -1) {
		if !contains(OfferPlaceholders, m[1]) {
			return invalid(field, "{{"+m[1]+"}} is not a placeholder; use "+strings.Join(OfferPlaceholders, ", "))
		}
	}
	return nil
}

func cleanOfferText(field, v string, max int, required bool) (string, error) {
	v = strings.ReplaceAll(strings.TrimSpace(v), "\r\n", "\n")
	if v == "" && required {
		return "", invalid(field, "this cannot be empty")
	}
	if utf8.RuneCountInString(v) > max {
		return "", invalid(field, fmt.Sprintf("keep this under %d characters", max+1))
	}
	return v, checkOfferPlaceholders(field, v)
}

// ---- templates ----

func (s *Service) offerTemplatesAllowed(c Caller, write bool) error {
	if write && !has(c, rbac.JobManageAny) {
		return forbidden("you cannot manage offer templates")
	}
	if !write && !readers(c) {
		return forbidden("you cannot view offer templates")
	}
	return nil
}

// OfferTemplates lists the company's offer templates.
func (s *Service) OfferTemplates(ctx context.Context, c Caller) ([]OfferTemplate, error) {
	o, err := s.offers()
	if err != nil {
		return nil, err
	}
	if err = s.offerTemplatesAllowed(c, false); err != nil {
		return nil, err
	}
	list, err := o.OfferTemplates(ctx, c.OrgID, c.UserID)
	if err != nil {
		return nil, err
	}
	s.nameOwners(ctx, c, list)
	return list, nil
}

// nameOwners fills in who made each template. A name that cannot be found is left out.
func (s *Service) nameOwners(ctx context.Context, c Caller, list []OfferTemplate) {
	ids := []string{}
	for i := range list {
		if id := list[i].OwnerID; id != "" && !contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if s.Names == nil || len(ids) == 0 {
		return
	}
	names, err := s.Names.Names(ctx, c.Region, ids)
	if err != nil {
		return
	}
	for i := range list {
		list[i].OwnerName = names[list[i].OwnerID]
	}
}

func (s *Service) namedTemplate(ctx context.Context, c Caller, t *OfferTemplate, err error) (*OfferTemplate, error) {
	if err != nil {
		return nil, err
	}
	one := []OfferTemplate{*t}
	s.nameOwners(ctx, c, one)
	return &one[0], nil
}

func cleanOfferTemplate(in OfferTemplateInput) (OfferTemplateInput, error) {
	var err error
	if in.Name, err = cleanName(in.Name, MaxTemplateName, "name"); err != nil {
		return in, err
	}
	if in.Body, err = cleanOfferText("body", in.Body, MaxOfferBody, true); err != nil {
		return in, err
	}
	if in.Visibility != nil && *in.Visibility != VisibleToMe && *in.Visibility != VisibleToEveryone {
		return in, invalid("visibility", "visibility must be me or everyone")
	}
	return in, nil
}

// CreateOfferTemplate adds a template. Needs job.manage_any.
func (s *Service) CreateOfferTemplate(ctx context.Context, c Caller, in OfferTemplateInput) (*OfferTemplate, error) {
	o, err := s.offers()
	if err != nil {
		return nil, err
	}
	if err = s.offerTemplatesAllowed(c, true); err != nil {
		return nil, err
	}
	if in, err = cleanOfferTemplate(in); err != nil {
		return nil, err
	}
	if list, lerr := o.OfferTemplates(ctx, c.OrgID, c.UserID); lerr == nil && len(list) >= MaxOfferTemplates {
		return nil, invalid("name", fmt.Sprintf("a company can have at most %d offer templates", MaxOfferTemplates))
	}
	t, err := o.CreateOfferTemplate(ctx, c.OrgID, c.UserID, in)
	return s.namedTemplate(ctx, c, t, err)
}

// UpdateOfferTemplate replaces a template's name and body, and its visibility when it is given. Only the person who made
// it can keep it to themselves.
func (s *Service) UpdateOfferTemplate(ctx context.Context, c Caller, id string, in OfferTemplateInput) (*OfferTemplate, error) {
	o, err := s.offers()
	if err != nil {
		return nil, err
	}
	if err = s.offerTemplatesAllowed(c, true); err != nil {
		return nil, err
	}
	if !formschema.IsUUID(id) {
		return nil, ErrNotFound
	}
	if in, err = cleanOfferTemplate(in); err != nil {
		return nil, err
	}
	if in.Visibility != nil && *in.Visibility == VisibleToMe {
		t, terr := o.OfferTemplate(ctx, c.OrgID, c.UserID, id)
		if terr != nil {
			return nil, terr
		}
		if t.OwnerID == "" || t.OwnerID != c.UserID {
			return nil, invalid("visibility", "only the person who made this template can keep it to themselves")
		}
	}
	t, err := o.UpdateOfferTemplate(ctx, c.OrgID, c.UserID, id, in)
	return s.namedTemplate(ctx, c, t, err)
}

// DeleteOfferTemplate removes a template; offers already made keep their text.
func (s *Service) DeleteOfferTemplate(ctx context.Context, c Caller, id string) error {
	o, err := s.offers()
	if err != nil {
		return err
	}
	if err = s.offerTemplatesAllowed(c, true); err != nil {
		return err
	}
	if !formschema.IsUUID(id) {
		return ErrNotFound
	}
	return o.DeleteOfferTemplate(ctx, c.OrgID, c.UserID, id)
}

// ---- offers (company side) ----

// OfferInput creates an offer.
type OfferInput struct {
	TemplateID   string
	Title        string // default: "Offer of employment: {job_title}"
	Body         string // the letter; overrides the template's
	Compensation string
	StartDate    string // YYYY-MM-DD
	Details      *OfferDetails
	// Document is the contract. Its words are the offer's, whatever Body says.
	Document        *OfferDocument
	CollaboratorIDs []string
	// Send sends the offer to the candidate right away, valid for ExpiresInDays (7 by default, 30 at most).
	Send          bool
	ExpiresInDays int
}

// OfferPatch changes a draft; nil leaves a field.
type OfferPatch struct {
	Title        *string
	Body         *string
	Compensation *string
	StartDate    *string
	Details      *OfferDetails
	// Document replaces the contract. With ClearDocument it is taken off instead.
	Document        *OfferDocument
	ClearDocument   bool
	CollaboratorIDs *[]string
}

// InCompany reports whether a user is one of the caller's company's people.
type InCompany func(ctx context.Context, userID string) (bool, error)

func (s *Service) offerDecider(ctx context.Context, c Caller, jobID, appID string) (OfferStore, error) {
	o, err := s.offers()
	if err != nil {
		return nil, err
	}
	a, err := s.access(ctx, c, jobID)
	if err != nil {
		return nil, err
	}
	if !canDecide(c, a) {
		return nil, forbidden("you cannot make offers on this job")
	}
	if !formschema.IsUUID(appID) {
		return nil, ErrNotFound
	}
	return o, nil
}

func (s *Service) senderName(ctx context.Context, c Caller) string {
	if s.Names != nil && c.UserID != "" {
		if n, err := s.Names.Names(ctx, c.Region, []string{c.UserID}); err == nil && strings.TrimSpace(n[c.UserID]) != "" {
			return n[c.UserID]
		}
	}
	return "the hiring team"
}

func cleanStartDate(field, v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return "", invalid(field, "enter a date as YYYY-MM-DD")
	}
	return v, nil
}

// offerValues are what the placeholders of an offer stand for. One without a value is there, and empty.
func (s *Service) offerValues(ctx context.Context, c Caller, st *ChangeState, o *Offer) map[string]string {
	when := ""
	if o.StartDate != "" {
		if t, err := time.Parse("2006-01-02", o.StartDate); err == nil {
			when = t.Format("2 January 2006")
		}
	}
	return map[string]string{"candidate_name": st.Name, "full_name": st.Name, "job_title": st.JobTitle, "company": st.Company,
		"company_name": st.Company, "sender_name": s.senderName(ctx, c), "start_date": when, "compensation": o.Compensation}
}

// renderOffer fills the placeholders of an offer's title or letter. One the service has no value for (the company's
// address) stays, to be seen and filled in.
func renderOffer(text string, vals map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(text, func(m string) string {
		if v, ok := vals[placeholderRe.FindStringSubmatch(m)[1]]; ok {
			return v
		}
		return m
	})
}

func offerTitle(title string, vals map[string]string) (string, error) {
	t, err := cleanOfferText("title", strings.Join(strings.Fields(title), " "), MaxOfferTitle, true)
	if err != nil {
		return "", err
	}
	return strings.Join(strings.Fields(renderOffer(t, vals)), " "), nil
}

// CreateOffer makes a draft offer for an application that is in review, and sends it when asked. A draft can be without
// words: its contract is set up later.
func (s *Service) CreateOffer(ctx context.Context, c Caller, jobID, appID string, in OfferInput, inCompany InCompany) (*Offer, error) {
	os, err := s.offerDecider(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	st, err := s.loadChange(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	if st.Status != StatusInReview {
		return nil, ErrInvalidTransition // an offer is made to a candidate in review: not received, flagged or decided
	}
	o := &Offer{ID: uuid.NewString(), JobID: jobID, ApplicationID: appID, Status: OfferDraft, CreatedBy: c.UserID, TemplateID: in.TemplateID}
	if in.Details != nil {
		if o.Details, err = cleanDetails(in.Details); err != nil {
			return nil, err
		}
		// The offer's own pay and start date follow the details when they are not given.
		if strings.TrimSpace(in.Compensation) == "" {
			in.Compensation = o.Details.payText()
		}
		if strings.TrimSpace(in.StartDate) == "" {
			in.StartDate = o.Details.StartDate
		}
	}
	if o.Compensation, err = cleanOfferText("compensation", in.Compensation, MaxOfferCompens, false); err != nil {
		return nil, err
	}
	if o.StartDate, err = cleanStartDate("start_date", in.StartDate); err != nil {
		return nil, err
	}
	if o.CollaboratorIDs, err = cleanCollaborators(ctx, in.CollaboratorIDs, nil, inCompany); err != nil {
		return nil, err
	}
	vals := s.offerValues(ctx, c, st, o)
	if in.Document != nil {
		// A file is uploaded to a draft, so a new offer has none yet.
		none := func(string) (*ContractFile, error) { return nil, ErrNotFound }
		if err = o.setDocument(in.Document, vals, none); err != nil {
			return nil, err
		}
	} else {
		body := in.Body
		if strings.TrimSpace(body) == "" && in.TemplateID != "" {
			if !formschema.IsUUID(in.TemplateID) {
				return nil, invalid("template_id", "unknown template")
			}
			t, terr := os.OfferTemplate(ctx, c.OrgID, c.UserID, in.TemplateID)
			if errors.Is(terr, ErrNotFound) {
				return nil, invalid("template_id", "unknown template")
			}
			if terr != nil {
				return nil, terr
			}
			body = t.Body
		}
		if body, err = cleanOfferText("body", body, MaxOfferBody, in.Send); err != nil {
			return nil, err
		}
		o.Body = renderOffer(body, vals)
	}
	title := in.Title
	if strings.TrimSpace(title) == "" {
		title = "Offer of employment: {{job_title}}"
	}
	if o.Title, err = offerTitle(title, vals); err != nil {
		return nil, err
	}
	if in.Send { // refused before anything is saved, not after
		if err = o.sendable(); err != nil {
			return nil, err
		}
		if _, err = offerDays(in.ExpiresInDays); err != nil {
			return nil, err
		}
	}
	if err = os.CreateOffer(ctx, c.OrgID, c.UserID, o); err != nil {
		return nil, err
	}
	if in.Send {
		return s.sendOffer(ctx, c, os, st, o, OfferSend{ExpiresInDays: in.ExpiresInDays})
	}
	return o, nil
}

// UpdateOffer changes a draft.
func (s *Service) UpdateOffer(ctx context.Context, c Caller, jobID, appID, id string, p OfferPatch, inCompany InCompany) (*Offer, error) {
	os, err := s.offerDecider(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	if !formschema.IsUUID(id) {
		return nil, ErrNotFound
	}
	o, err := os.Offer(ctx, c.OrgID, jobID, appID, id, s.now())
	if err != nil {
		return nil, err
	}
	if o.Status != OfferDraft {
		return nil, ErrOfferNotDraft
	}
	st, err := s.loadChange(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	prev := o.Sequence
	if p.Compensation != nil {
		if o.Compensation, err = cleanOfferText("compensation", *p.Compensation, MaxOfferCompens, false); err != nil {
			return nil, err
		}
	}
	if p.StartDate != nil {
		if o.StartDate, err = cleanStartDate("start_date", *p.StartDate); err != nil {
			return nil, err
		}
	}
	if p.Details != nil {
		if o.Details, err = cleanDetails(p.Details); err != nil {
			return nil, err
		}
	}
	if p.CollaboratorIDs != nil {
		if o.CollaboratorIDs, err = cleanCollaborators(ctx, *p.CollaboratorIDs, o.CollaboratorIDs, inCompany); err != nil {
			return nil, err
		}
	}
	vals := s.offerValues(ctx, c, st, o)
	if p.Title != nil {
		if o.Title, err = offerTitle(*p.Title, vals); err != nil {
			return nil, err
		}
	}
	find := func(fid string) (*ContractFile, error) { return os.OfferFile(ctx, c.OrgID, o.ID, fid) }
	if p.ClearDocument {
		o.Document, o.Body, o.TemplateID = nil, "", ""
	}
	switch {
	case p.Document != nil:
		if err = o.setDocument(p.Document, vals, find); err != nil {
			return nil, err
		}
	case p.Body != nil && o.Document != nil && o.Document.Source == SourceUpload:
		return nil, invalid("body", "a contract is words or a file, not both")
	case p.Body != nil:
		b, berr := cleanOfferText("body", *p.Body, MaxOfferBody, false)
		if berr != nil {
			return nil, berr
		}
		o.Body = renderOffer(b, vals)
		if o.Document != nil {
			o.Document.Body = o.Body
		}
	case o.Document != nil: // the pay or the date may be what it was waiting for
		if err = o.setDocument(o.Document, vals, find); err != nil {
			return nil, err
		}
	}
	o.Sequence++
	if err = os.SaveDraft(ctx, c.OrgID, c.UserID, o, prev); err != nil {
		return nil, err
	}
	return o, s.linkFile(ctx, c.OrgID, o)
}

// DeleteDraft throws a draft away. An offer that was sent is withdrawn instead, and kept.
func (s *Service) DeleteDraft(ctx context.Context, c Caller, jobID, appID, id string) error {
	os, err := s.offerDecider(ctx, c, jobID, appID)
	if err != nil {
		return err
	}
	if !formschema.IsUUID(id) {
		return ErrNotFound
	}
	keys, err := os.DeleteDraft(ctx, c.OrgID, jobID, appID, id)
	if err != nil {
		return err
	}
	s.forgetFiles(ctx, os, c.OrgID, append(keys, contractKey(c.OrgID, id)))
	return nil
}

// OfferSend is how an offer goes out.
type OfferSend struct {
	// ExpiresInDays is how long the link works: DefaultOfferDays when 0.
	ExpiresInDays int
	// Email is the message that carries the link, written by a person; nil for the standard one.
	Email *MessageInput
}

// SendOffer sends a draft, or sends a sent offer again with a new link (the earlier link stops working).
func (s *Service) SendOffer(ctx context.Context, c Caller, jobID, appID, id string, in OfferSend) (*Offer, error) {
	os, err := s.offerDecider(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	if !formschema.IsUUID(id) {
		return nil, ErrNotFound
	}
	o, err := os.Offer(ctx, c.OrgID, jobID, appID, id, s.now())
	if err != nil {
		return nil, err
	}
	st, err := s.loadChange(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	if st.Status != StatusInReview {
		return nil, ErrInvalidTransition
	}
	return s.sendOffer(ctx, c, os, st, o, in)
}

func offerDays(days int) (int, error) {
	if days == 0 {
		return DefaultOfferDays, nil
	}
	if days < 1 || days > MaxOfferDays {
		return 0, invalid("expires_in_days", fmt.Sprintf("choose between 1 and %d days", MaxOfferDays))
	}
	return days, nil
}

func (s *Service) sendOffer(ctx context.Context, c Caller, os OfferStore, st *ChangeState, o *Offer, in OfferSend) (*Offer, error) {
	if o.Status != OfferDraft && o.Status != OfferSent && o.Status != OfferViewed {
		return nil, ErrOfferClosed
	}
	if err := o.sendable(); err != nil {
		return nil, err
	}
	days, err := offerDays(in.ExpiresInDays)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	exp := now.AddDate(0, 0, days)
	token, hash, err := NewOfferToken(c.Region)
	if err != nil {
		return nil, err
	}
	if o.DocHash, err = o.TermsHash(); err != nil {
		return nil, err
	}
	o.ExpiresAt, o.SentTo = &exp, st.Email
	msg, err := s.offerMessage(ctx, c, st, o, in.Email)
	if err != nil {
		return nil, err
	}
	msg.Secret, msg.ScheduledAt = token, now
	if err = s.attachContract(ctx, c, st, o, msg); err != nil {
		return nil, err
	}
	if err = os.SendOffer(ctx, c.OrgID, c.UserID, o, hash, msg, now); err != nil {
		for _, f := range msg.Files {
			_ = s.Docs.Delete(context.WithoutCancel(ctx), f.ObjectKey)
		}
		return nil, err
	}
	o.Status, o.SentAt, o.ViewedAt = OfferSent, &now, nil
	return o, nil
}

// WithdrawOffer takes back an offer that was not answered.
func (s *Service) WithdrawOffer(ctx context.Context, c Caller, jobID, appID, id string) error {
	os, err := s.offerDecider(ctx, c, jobID, appID)
	if err != nil {
		return err
	}
	if !formschema.IsUUID(id) {
		return ErrNotFound
	}
	return os.WithdrawOffer(ctx, c.OrgID, c.UserID, jobID, appID, id, s.now().UTC())
}

// Offers lists an application's offers, newest first. Anyone who can see the job can.
func (s *Service) Offers(ctx context.Context, c Caller, jobID, appID string) ([]Offer, error) {
	os, err := s.offers()
	if err != nil {
		return nil, err
	}
	if _, err = s.access(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !formschema.IsUUID(appID) {
		return nil, ErrNotFound
	}
	list, err := os.Offers(ctx, c.OrgID, jobID, appID, s.now())
	if err != nil {
		return nil, err
	}
	for i := range list {
		if err = s.linkFile(ctx, c.OrgID, &list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// OfferAudit returns an offer's audit trail, oldest first.
func (s *Service) OfferAudit(ctx context.Context, c Caller, jobID, appID, id string) ([]OfferEvent, error) {
	os, err := s.offers()
	if err != nil {
		return nil, err
	}
	if _, err = s.access(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !formschema.IsUUID(appID) || !formschema.IsUUID(id) {
		return nil, ErrNotFound
	}
	return os.OfferEvents(ctx, c.OrgID, jobID, appID, id)
}

// OfferDocument returns a download link for the signed document, writing it first if it is not there yet.
func (s *Service) OfferDocument(ctx context.Context, c Caller, jobID, appID, id string) (*FileLink, error) {
	os, err := s.offers()
	if err != nil {
		return nil, err
	}
	if _, err = s.access(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !formschema.IsUUID(appID) || !formschema.IsUUID(id) {
		return nil, ErrNotFound
	}
	o, err := os.Offer(ctx, c.OrgID, jobID, appID, id, s.now())
	if err != nil {
		return nil, err
	}
	if o.Status != OfferSigned {
		st, err := s.loadChange(ctx, c, jobID, appID)
		if err != nil {
			return nil, err
		}
		return s.contractLink(ctx, c.OrgID, o, st.Company, st.Name)
	}
	return s.documentLink(ctx, os, c.OrgID, o)
}

func (s *Service) documentLink(ctx context.Context, os OfferStore, tenantID string, o *Offer) (*FileLink, error) {
	if s.Docs == nil || s.DocWriter == nil {
		return nil, ErrNoOffers
	}
	key := o.PDFKey
	if key == "" {
		var err error
		if key, err = s.writeDocument(ctx, os, tenantID, o.ID); err != nil {
			return nil, err
		}
	}
	name := "offer-signed.pdf"
	url, err := s.Docs.PresignGet(ctx, key, blob.GetOptions{TTL: FileLinkTTL, Filename: name, ContentType: "application/pdf"})
	if err != nil {
		return nil, fmt.Errorf("applications: link to the signed offer: %w", err)
	}
	return &FileLink{URL: url, Filename: name, ExpiresAt: s.now().Add(FileLinkTTL)}, nil
}

// writeDocument makes the signed document of an offer and stores it.
func (s *Service) writeDocument(ctx context.Context, os OfferStore, tenantID, offerID string) (string, error) {
	d, err := os.DocumentData(ctx, tenantID, offerID)
	if err != nil {
		return "", err
	}
	if d.File, err = s.contractFile(ctx, tenantID, &d.Offer); err != nil {
		return "", err
	}
	pdf, err := s.DocWriter(ctx, d)
	if err != nil {
		return "", fmt.Errorf("applications: write the signed offer: %w", err)
	}
	key := fmt.Sprintf("offers/%s/%s/signed.pdf", tenantID, offerID)
	if err = s.Docs.Put(ctx, key, bytes.NewReader(pdf), int64(len(pdf)), "application/pdf"); err != nil {
		return "", fmt.Errorf("applications: store the signed offer: %w", err)
	}
	if err = os.SetOfferDocument(ctx, tenantID, offerID, key); err != nil {
		return "", err
	}
	return key, nil
}

// ---- the candidate's side ----

// ViewOffer shows the offer behind a link and records the view.
func (s *Service) ViewOffer(ctx context.Context, tenantID, tokenHash string, m Meta) (*PublicOffer, error) {
	os, err := s.offers()
	if err != nil {
		return nil, err
	}
	p, err := os.ViewOffer(ctx, tenantID, tokenHash, m, s.now().UTC())
	if err != nil {
		return nil, err
	}
	// The company and the job belong on the page in every state, an expired or closed offer included.
	if ref, rerr := os.OfferByToken(ctx, tenantID, tokenHash); rerr == nil && s.Jobs != nil {
		if j, jerr := s.Jobs.JobSummary(ctx, tenantID, ref.JobID); jerr == nil {
			p.Company, p.JobTitle = j.Company, j.Title
		}
	}
	p.sides()
	if p.Document != nil {
		p.Document.TemplateID = "" // the company's own business
		if p.Document.File != nil && s.Docs != nil {
			if p.Document.File.URL, err = s.fileURL(ctx, tenantID, p.OfferID, p.Document.File.ID); err != nil {
				return nil, err
			}
		}
	}
	return p, nil
}

// OfferTenant is the company of an offer link that does not carry it. An unknown link is ErrNotFound.
func (s *Service) OfferTenant(ctx context.Context, tokenHash string) (string, error) {
	os, err := s.offers()
	if err != nil {
		return "", err
	}
	return os.TenantByOfferToken(ctx, tokenHash)
}

// SignOffer records the candidate's signature. Signing hires them: the application moves to Hired in the same
// transaction, the retention clock starts and the candidate gets a confirmation. The signed document is written
// afterwards, and again on demand if that fails.
func (s *Service) SignOffer(ctx context.Context, tenantID, tokenHash string, in SignInput, m Meta) (*PublicOffer, error) {
	os, err := s.offers()
	if err != nil {
		return nil, err
	}
	name := strings.Join(strings.Fields(in.FullName), " ")
	if utf8.RuneCountInString(name) < 2 || utf8.RuneCountInString(name) > MaxSignedName || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, invalid("full_name", "type your full name")
	}
	if !in.Consent {
		return nil, invalid("consent", "you need to agree to sign electronically")
	}
	ref, err := os.OfferByToken(ctx, tenantID, tokenHash)
	if err != nil {
		return nil, err
	}
	st, err := s.Store.LoadChange(ctx, tenantID, ref.JobID, ref.AppID)
	if err != nil {
		return nil, err
	}
	// The signature must be the candidate's own name, as the offer shows it.
	if !strings.EqualFold(name, strings.Join(strings.Fields(st.Name), " ")) {
		return nil, invalid("full_name", "type your name as it appears on the offer: "+st.Name)
	}
	j, err := s.Jobs.JobSummary(ctx, tenantID, ref.JobID)
	if err != nil {
		return nil, err
	}
	if ref.Status != OfferSent && ref.Status != OfferViewed {
		return nil, ErrOfferClosed
	}
	now := s.now().UTC()
	cur, err := os.Offer(ctx, tenantID, ref.JobID, ref.AppID, ref.OfferID, now)
	if err != nil {
		return nil, err
	}
	var fields []ContractField
	if cur.Document != nil {
		fields = cur.Document.Fields
	}
	values, err := s.cleanAnswers(ctx, fields, in.Values)
	if err != nil {
		return nil, err
	}
	rec := &SignRecord{Values: values, TermsHash: cur.DocHash, TokenHash: tokenHash, Name: name, Now: now, Meta: m, ConsentHash: ConsentHash(), RetentionMonths: j.RetentionMonths}
	rec.Confirmation = &NewMessage{JobID: ref.JobID, AppID: ref.AppID, Company: j.Company, JobTitle: j.Title, Status: MsgQueued, ScheduledAt: now,
		Subject: "We recorded your signature for " + j.Title,
		Body: fmt.Sprintf("Hi %s,\n\nThank you. %s has your signature on the offer for %s, recorded on %s. They will be in touch with the next steps.",
			st.Name, j.Company, j.Title, now.Format("2 January 2006"))}
	if mm, merr := s.messages(); merr == nil {
		rec.Confirmation.ReplyTo, _ = mm.ReplyTo(ctx, tenantID)
	}
	o, err := os.SignOffer(ctx, tenantID, rec)
	if err != nil {
		return nil, err
	}
	if s.Docs != nil && s.DocWriter != nil {
		_, _ = s.writeDocument(ctx, os, tenantID, o.ID) // best effort: written again on demand
	}
	out := &PublicOffer{Status: OfferSigned, Title: o.Title, Body: o.Body, Company: j.Company, JobTitle: j.Title, CandidateName: st.Name,
		Compensation: o.Compensation, StartDate: o.StartDate, SignedAt: o.SignedAt, SignedName: o.SignedName, ConsentText: ConsentText,
		HasDocument: s.Docs != nil && s.DocWriter != nil, Values: values}
	out.sides()
	return out, nil
}

// PublicOfferDocument returns a link to the contract to the candidate it was sent to: as it is, or as they signed it.
func (s *Service) PublicOfferDocument(ctx context.Context, tenantID, tokenHash string) (*FileLink, error) {
	os, err := s.offers()
	if err != nil {
		return nil, err
	}
	ref, err := os.OfferByToken(ctx, tenantID, tokenHash)
	if err != nil {
		return nil, err
	}
	o, err := os.Offer(ctx, tenantID, ref.JobID, ref.AppID, ref.OfferID, s.now())
	if err != nil {
		return nil, err
	}
	switch o.Status {
	case OfferSigned:
		if o.SignedAt == nil || s.now().After(o.SignedAt.Add(SignedLinkTTL)) {
			return nil, ErrNotFound
		}
		return s.documentLink(ctx, os, tenantID, o)
	case OfferSent, OfferViewed: // to read before signing
		st, err := s.Store.LoadChange(ctx, tenantID, ref.JobID, ref.AppID)
		if err != nil {
			return nil, err
		}
		j, err := s.Jobs.JobSummary(ctx, tenantID, ref.JobID)
		if err != nil {
			return nil, err
		}
		return s.contractLink(ctx, tenantID, o, j.Company, st.Name)
	}
	return nil, ErrNotFound
}

// DeclineOffer records that the candidate said no.
func (s *Service) DeclineOffer(ctx context.Context, tenantID, tokenHash, reason, message string, m Meta) error {
	os, err := s.offers()
	if err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxDeclineReason {
		return invalid("reason", fmt.Sprintf("keep this under %d characters", MaxDeclineReason+1))
	}
	message = strings.TrimSpace(strings.ReplaceAll(message, "\r\n", "\n"))
	if err = plainText("message", message, MaxDeclineReason, true); err != nil {
		return err
	}
	return os.DeclineOffer(ctx, tenantID, tokenHash, reason, message, m, s.now().UTC())
}
