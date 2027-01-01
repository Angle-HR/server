package applications

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

// Limits of candidate email.
const (
	MaxTemplateName    = 60
	MaxSubject         = 200
	MaxTemplateBody    = 10000
	MaxMessageBody     = 12000
	MaxTemplates       = 50
	MaxPerApplication  = 10  // messages to one candidate in 24 hours
	MaxPerCompany      = 500 // messages by one company in 24 hours
	MaxScheduleDays    = 90  // how far ahead a message can be scheduled
	MinScheduleSeconds = 60  // a scheduled message is at least this far in the future
	MaxReplyTo         = 254
)

// Message statuses.
const (
	MsgScheduled = "scheduled"
	MsgQueued    = "queued"
	MsgSent      = "sent"
	MsgFailed    = "failed"
	MsgCancelled = "cancelled"
)

// Errors of candidate email.
var (
	// ErrQuota: the application or the company reached its daily limit of messages.
	ErrQuota = errors.New("applications: message limit reached")
	// ErrNotCancellable: the message was sent, failed or cancelled already.
	ErrNotCancellable = errors.New("applications: message is not waiting to be sent")
	// ErrNoMessages: the service has no message store.
	ErrNoMessages = errors.New("applications: candidate email is not available")
)

// Template is a reusable email.
type Template struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Subject   string    `json:"subject"`
	Body      string    `json:"body"`
	UpdatedAt time.Time `json:"updated_at"`
	// Stages are the stage kinds the template is meant for, or StageAll. Empty when nobody said.
	Stages []string `json:"stages"`
	// Visibility is VisibleToMe or VisibleToEveryone.
	Visibility string `json:"visibility"`
	CreatedBy  string `json:"created_by,omitempty"`
}

// Who sees a template, and the stage value that stands for every stage.
const (
	VisibleToMe       = "me"
	VisibleToEveryone = "everyone"
	StageAll          = "all"
)

var templateStages = []string{StageAll, KindApplied, KindShortlisted, KindInterview, KindOffer, KindHired, KindDisqualified, KindCustom}

// TemplateInput is what a person saves as a template.
type TemplateInput struct {
	Name, Subject, Body string
	// Stages and Visibility, when nil, are left as they are; a new template is then for no stage in particular and
	// for everyone.
	Stages     *[]string
	Visibility *string
}

// Message is an email to a candidate, as the history shows it.
type Message struct {
	ID          string     `json:"id"`
	SenderID    string     `json:"sender_id,omitempty"`
	TemplateID  string     `json:"template_id,omitempty"`
	Subject     string     `json:"subject"`
	Body        string     `json:"body"`
	Status      string     `json:"status"`
	ScheduledAt time.Time  `json:"scheduled_at"`
	SentAt      *time.Time `json:"sent_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// Error is a short reason when Status is failed.
	Error       string       `json:"error,omitempty"`
	Attachments []Attachment `json:"attachments"`
}

// NewMessage is a message to store: the text is already rendered.
type NewMessage struct {
	JobID, AppID, SenderID, TemplateID string
	Subject, Body, ReplyTo, Company    string
	// ICS is the calendar event of an interview invite, update or cancellation.
	ICS string
	// Secret is carried to the sender and cleared once the message has gone: the token of an offer link, which the
	// body names as {{offer_link}}.
	Secret string
	// JobTitle is the job\'s title, for the footer of the email.
	JobTitle    string
	Status      string // MsgScheduled or MsgQueued
	ScheduledAt time.Time
	// AttachmentIDs are uploaded files to send with the message.
	AttachmentIDs []string
	// Files are files the service made for this message, already stored.
	Files []Attachment
	// Enforce applies the daily limits. Messages that come with a decision skip them.
	Enforce bool
}

// MessageStore is the part of the store that keeps templates, messages and the reply-to address. A template that is
// somebody else's own does not exist for actorID: it is not listed, read, changed or deleted.
type MessageStore interface {
	Templates(ctx context.Context, tenantID, actorID string) ([]Template, error)
	Template(ctx context.Context, tenantID, actorID, id string) (*Template, error)
	CreateTemplate(ctx context.Context, tenantID, actorID string, in TemplateInput) (*Template, error)
	UpdateTemplate(ctx context.Context, tenantID, actorID, id string, in TemplateInput) (*Template, error)
	DeleteTemplate(ctx context.Context, tenantID, actorID, id string) error
	ReplyTo(ctx context.Context, tenantID string) (string, error)
	SetReplyTo(ctx context.Context, tenantID, actorID, replyTo string) error
	QueueMessage(ctx context.Context, tenantID string, m *NewMessage) (*Message, error)
	Messages(ctx context.Context, tenantID, jobID, appID string) ([]Message, error)
	CancelMessage(ctx context.Context, tenantID, jobID, appID, id string) error
}

func (s *Service) messages() (MessageStore, error) {
	if s.Mail == nil {
		return nil, ErrNoMessages
	}
	return s.Mail, nil
}

// Placeholders a template or a message may use, written {{name}}, or {{name|text}} to say what stands there when
// there is no value. The service fills those it knows (placeholderValues); the others are filled by the person
// writing the email, before it is sent.
var Placeholders = []string{
	"candidate_name", "full_name", "first_name", "last_name", "job_title", "company", "company_name", "sender_name",
	"sender_title", "sender_phone", "interview_date", "duration", "meeting_link", "booking_link", "interviewer_name",
	"interviewer_title", "privacy_notice_link", "careers_page",
}

// optionalPlaceholders are left out of an email when they have no value. Any other stops it.
var optionalPlaceholders = []string{"last_name", "sender_title", "sender_phone", "interviewer_title"}

var (
	placeholderRe = regexp.MustCompile(`\{\{\s*([a-zA-Z_]*)\s*\}\}`)
	variableRe    = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_]*)\s*(?:\|([^{}]*))?\}\}`)
)

// checkPlaceholders returns the first unknown placeholder, or "". more are allowed besides Placeholders.
func checkPlaceholders(text string, more []string) string {
	for _, m := range variableRe.FindAllStringSubmatch(text, -1) {
		if !contains(Placeholders, m[1]) && !contains(more, m[1]) {
			return "{{" + m[1] + "}}"
		}
	}
	return ""
}

// fill puts each placeholder's value in the text, or else its own fallback. It returns the first one that has
// neither and cannot be left out. A line that only held placeholders which came out empty goes with them, so a
// signature has no gap in it. Like Render it replaces in one pass: a value cannot add a placeholder.
func fill(text string, vals map[string]string) (filled, missing string) {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, line := range lines {
		got := variableRe.ReplaceAllStringFunc(line, func(m string) string {
			p := variableRe.FindStringSubmatch(m)
			if v := strings.TrimSpace(vals[p[1]]); v != "" {
				return v
			}
			if !strings.Contains(m, "|") && !contains(optionalPlaceholders, p[1]) && missing == "" {
				missing = p[1]
			}
			return p[2]
		})
		if got != line && strings.TrimSpace(got) == "" {
			continue
		}
		out = append(out, got)
	}
	return strings.Join(out, "\n"), missing
}

// placeholderValues are the placeholders the service fills by itself.
func (s *Service) placeholderValues(st *ChangeState, sender string) map[string]string {
	vals := map[string]string{
		"candidate_name": st.Name, "full_name": st.Name, "job_title": st.JobTitle,
		"company": st.Company, "company_name": st.Company, "sender_name": sender,
	}
	if names := strings.Fields(st.Name); len(names) > 0 {
		vals["first_name"], vals["last_name"] = names[0], strings.Join(names[1:], " ")
	}
	if s.NoticeURL != nil && st.PublicID != "" {
		vals["privacy_notice_link"] = s.NoticeURL(st.PublicID)
	}
	return vals
}

// Render fills the placeholders. A value cannot add a placeholder of its own: the text is replaced in one pass.
func Render(text string, vals map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(text, func(m string) string {
		return vals[placeholderRe.FindStringSubmatch(m)[1]]
	})
}

func cleanText(field, v string, max int, more ...string) (string, error) {
	v = strings.ReplaceAll(strings.TrimSpace(v), "\r\n", "\n")
	if v == "" {
		return "", invalid(field, "this cannot be empty")
	}
	if utf8.RuneCountInString(v) > max {
		return "", invalid(field, fmt.Sprintf("keep this under %d characters", max+1))
	}
	if bad := checkPlaceholders(v, more); bad != "" {
		return "", invalid(field, bad+" is not a placeholder; use "+strings.Join(append(append([]string{}, Placeholders...), more...), ", "))
	}
	return v, nil
}

func cleanSubject(v string, more ...string) (string, error) {
	v = strings.Join(strings.Fields(v), " ") // one line
	return cleanText("subject", v, MaxSubject, more...)
}

func readers(c Caller) bool { return has(c, rbac.JobViewAll) || has(c, rbac.JobViewAssigned) }

// Templates lists the company's email templates.
func (s *Service) Templates(ctx context.Context, c Caller) ([]Template, error) {
	m, err := s.messages()
	if err != nil {
		return nil, err
	}
	if !readers(c) {
		return nil, forbidden("you cannot view email templates")
	}
	return m.Templates(ctx, c.OrgID, c.UserID)
}

func cleanTemplate(in TemplateInput) (TemplateInput, error) {
	var err error
	if in.Name, err = cleanName(in.Name, MaxTemplateName, "name"); err != nil {
		return in, err
	}
	if in.Subject, err = cleanSubject(in.Subject); err != nil {
		return in, err
	}
	if in.Body, err = cleanText("body", in.Body, MaxTemplateBody); err != nil {
		return in, err
	}
	if in.Stages != nil {
		stages := []string{}
		for _, k := range *in.Stages {
			if !contains(templateStages, k) {
				return in, invalid("stages", "choose from "+strings.Join(templateStages, ", "))
			}
			if !contains(stages, k) {
				stages = append(stages, k)
			}
		}
		in.Stages = &stages
	}
	if in.Visibility != nil && *in.Visibility != VisibleToMe && *in.Visibility != VisibleToEveryone {
		return in, invalid("visibility", "visibility must be me or everyone")
	}
	return in, nil
}

// CreateTemplate adds a template. Needs job.manage_any.
func (s *Service) CreateTemplate(ctx context.Context, c Caller, in TemplateInput) (*Template, error) {
	m, err := s.messages()
	if err != nil {
		return nil, err
	}
	if !has(c, rbac.JobManageAny) {
		return nil, forbidden("you cannot manage email templates")
	}
	if in, err = cleanTemplate(in); err != nil {
		return nil, err
	}
	if list, lerr := m.Templates(ctx, c.OrgID, c.UserID); lerr == nil && len(list) >= MaxTemplates {
		return nil, invalid("name", fmt.Sprintf("a company can have at most %d templates", MaxTemplates))
	}
	return m.CreateTemplate(ctx, c.OrgID, c.UserID, in)
}

// UpdateTemplate replaces a template's name, subject and body, and its stages and visibility when they are given.
// Only the person who made a template can keep it to themselves: nobody takes one away from the team, or hides it
// from its author.
func (s *Service) UpdateTemplate(ctx context.Context, c Caller, id string, in TemplateInput) (*Template, error) {
	m, err := s.messages()
	if err != nil {
		return nil, err
	}
	if !has(c, rbac.JobManageAny) {
		return nil, forbidden("you cannot manage email templates")
	}
	if !formschema.IsUUID(id) {
		return nil, ErrNotFound
	}
	if in, err = cleanTemplate(in); err != nil {
		return nil, err
	}
	if in.Visibility != nil && *in.Visibility == VisibleToMe {
		t, err := m.Template(ctx, c.OrgID, c.UserID, id)
		if err != nil {
			return nil, err
		}
		if t.CreatedBy == "" || t.CreatedBy != c.UserID {
			return nil, invalid("visibility", "only the person who made this template can keep it to themselves")
		}
	}
	return m.UpdateTemplate(ctx, c.OrgID, c.UserID, id, in)
}

// DeleteTemplate removes a template; messages already sent from it keep their text.
func (s *Service) DeleteTemplate(ctx context.Context, c Caller, id string) error {
	m, err := s.messages()
	if err != nil {
		return err
	}
	if !has(c, rbac.JobManageAny) {
		return forbidden("you cannot manage email templates")
	}
	if !formschema.IsUUID(id) {
		return ErrNotFound
	}
	return m.DeleteTemplate(ctx, c.OrgID, c.UserID, id)
}

// ReplyTo returns the address replies to candidate emails go to ("" when none is set).
func (s *Service) ReplyTo(ctx context.Context, c Caller) (string, error) {
	m, err := s.messages()
	if err != nil {
		return "", err
	}
	if !readers(c) {
		return "", forbidden("you cannot view email settings")
	}
	return m.ReplyTo(ctx, c.OrgID)
}

// SetReplyTo sets (or, when empty, clears) the reply-to address. Needs job.manage_any.
func (s *Service) SetReplyTo(ctx context.Context, c Caller, addr string) (string, error) {
	m, err := s.messages()
	if err != nil {
		return "", err
	}
	if !has(c, rbac.JobManageAny) {
		return "", forbidden("you cannot change email settings")
	}
	addr = strings.TrimSpace(addr)
	if addr != "" {
		a, perr := mail.ParseAddress(addr)
		if perr != nil || a.Name != "" || a.Address != addr || len(addr) > MaxReplyTo || strings.ContainsAny(addr, "\r\n") {
			return "", invalid("reply_to", "enter an email address")
		}
	}
	return addr, m.SetReplyTo(ctx, c.OrgID, c.UserID, addr)
}

// MessageInput is what a person writes to a candidate: a template, or a subject and body, and optionally when.
type MessageInput struct {
	TemplateID string
	Subject    string
	Body       string
	// ScheduleAt, when set, sends the message then instead of now.
	ScheduleAt *time.Time
	// AttachmentIDs are files uploaded to the application (at most 3), sent with the message.
	AttachmentIDs []string
}

// Preview is a message as the candidate would get it.
type Preview struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// compose resolves the template, validates and renders the text for this candidate. extra are placeholders only this
// message has, with their values.
func (s *Service) compose(ctx context.Context, c Caller, st *ChangeState, in MessageInput, extra map[string]string) (*Preview, string, error) {
	m, err := s.messages()
	if err != nil {
		return nil, "", err
	}
	subject, body := in.Subject, in.Body
	if in.TemplateID != "" {
		if !formschema.IsUUID(in.TemplateID) {
			return nil, "", invalid("template_id", "unknown template")
		}
		t, terr := m.Template(ctx, c.OrgID, c.UserID, in.TemplateID)
		if errors.Is(terr, ErrNotFound) {
			return nil, "", invalid("template_id", "unknown template")
		}
		if terr != nil {
			return nil, "", terr
		}
		if strings.TrimSpace(subject) == "" {
			subject = t.Subject
		}
		if strings.TrimSpace(body) == "" {
			body = t.Body
		}
	}
	more := make([]string, 0, len(extra))
	for k := range extra {
		more = append(more, k)
	}
	sort.Strings(more)
	sub, err := cleanSubject(subject, more...)
	if err != nil {
		return nil, "", err
	}
	b, err := cleanText("body", body, MaxMessageBody, more...)
	if err != nil {
		return nil, "", err
	}
	sender := "the hiring team"
	if s.Names != nil && c.UserID != "" {
		if n, nerr := s.Names.Names(ctx, c.Region, []string{c.UserID}); nerr == nil && strings.TrimSpace(n[c.UserID]) != "" {
			sender = n[c.UserID]
		}
	}
	vals := s.placeholderValues(st, sender)
	for k, v := range extra {
		vals[k] = v
	}
	sub, missing := fill(sub, vals)
	if missing != "" {
		return nil, "", invalid("subject", noValue(missing))
	}
	if b, missing = fill(b, vals); missing != "" {
		return nil, "", invalid("body", noValue(missing))
	}
	out := &Preview{Subject: cleanHeaderText(sub), Body: strings.TrimSpace(b)}
	if out.Subject == "" || strings.TrimSpace(out.Body) == "" {
		return nil, "", invalid("body", "the message is empty once the placeholders are filled")
	}
	if utf8.RuneCountInString(out.Subject) > MaxSubject {
		return nil, "", invalid("subject", fmt.Sprintf("keep the subject under %d characters once filled", MaxSubject+1))
	}
	if utf8.RuneCountInString(out.Body) > MaxMessageBody {
		return nil, "", invalid("body", fmt.Sprintf("keep this under %d characters once filled", MaxMessageBody+1))
	}
	reply, err := m.ReplyTo(ctx, c.OrgID)
	return out, reply, err
}

func noValue(placeholder string) string {
	return fmt.Sprintf("there is no value for {{%s}}; write it in, or say what to use instead: {{%s|text}}", placeholder, placeholder)
}

// sendTime works out when a message goes: now, or at the time asked for.
func (s *Service) sendTime(field string, at *time.Time) (status string, when time.Time, err error) {
	now := s.now().UTC()
	if at == nil {
		return MsgQueued, now, nil
	}
	when = at.UTC()
	if when.Before(now.Add(MinScheduleSeconds*time.Second)) || when.After(now.AddDate(0, 0, MaxScheduleDays)) {
		return "", when, invalid(field, fmt.Sprintf("choose a time between a minute and %d days from now", MaxScheduleDays))
	}
	return MsgScheduled, when, nil
}

// cleanHeaderText keeps a subject on one line.
func cleanHeaderText(v string) string { return strings.Join(strings.Fields(v), " ") }

// messageTarget finds the application's candidate and checks the caller may write to them: the people who decide
// on the job. Candidates who withdrew are not written to.
func (s *Service) messageTarget(ctx context.Context, c Caller, jobID, appID string) (*ChangeState, error) {
	a, err := s.access(ctx, c, jobID)
	if err != nil {
		return nil, err
	}
	if !canDecide(c, a) {
		return nil, forbidden("you cannot email candidates of this job")
	}
	if !formschema.IsUUID(appID) {
		return nil, ErrNotFound
	}
	st, err := s.loadChange(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	if st.Status == StatusWithdrawn {
		return nil, ErrInvalidTransition
	}
	return st, nil
}

// PreviewMessage renders a message for the application's candidate without sending it.
func (s *Service) PreviewMessage(ctx context.Context, c Caller, jobID, appID string, in MessageInput) (*Preview, error) {
	st, err := s.messageTarget(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	p, _, err := s.compose(ctx, c, st, in, nil)
	return p, err
}

// SendMessage emails the application's candidate now, or at in.ScheduleAt. The recipient is always the
// application's candidate.
func (s *Service) SendMessage(ctx context.Context, c Caller, jobID, appID string, in MessageInput) (*Message, error) {
	st, err := s.messageTarget(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	p, reply, err := s.compose(ctx, c, st, in, nil)
	if err != nil {
		return nil, err
	}
	ids, err := cleanAttachmentIDs(in.AttachmentIDs)
	if err != nil {
		return nil, err
	}
	status, when, err := s.sendTime("schedule_at", in.ScheduleAt)
	if err != nil {
		return nil, err
	}
	nm := &NewMessage{JobID: jobID, AppID: appID, SenderID: c.UserID, TemplateID: in.TemplateID, Subject: p.Subject, Body: p.Body,
		ReplyTo: reply, Company: st.Company, JobTitle: st.JobTitle, Status: status, ScheduledAt: when, Enforce: true, AttachmentIDs: ids}
	m, _ := s.messages()
	return m.QueueMessage(ctx, c.OrgID, nm)
}

// Messages lists the emails sent to the application's candidate, newest first. Anyone who can see the job can.
func (s *Service) Messages(ctx context.Context, c Caller, jobID, appID string) ([]Message, error) {
	m, err := s.messages()
	if err != nil {
		return nil, err
	}
	if _, err = s.access(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !formschema.IsUUID(appID) {
		return nil, ErrNotFound
	}
	return m.Messages(ctx, c.OrgID, jobID, appID)
}

// CancelMessage stops a scheduled or queued message that has not gone out.
func (s *Service) CancelMessage(ctx context.Context, c Caller, jobID, appID, id string) error {
	m, err := s.messages()
	if err != nil {
		return err
	}
	a, err := s.access(ctx, c, jobID)
	if err != nil {
		return err
	}
	if !canDecide(c, a) {
		return forbidden("you cannot email candidates of this job")
	}
	if !formschema.IsUUID(appID) || !formschema.IsUUID(id) {
		return ErrNotFound
	}
	return m.CancelMessage(ctx, c.OrgID, jobID, appID, id)
}

// decisionMessage renders the message that goes with a decision. It replaces the standard decision email, so the
// candidate gets one email, written by a person.
func (s *Service) decisionMessage(ctx context.Context, c Caller, st *ChangeState, jobID, appID string, in *MessageInput) (*NewMessage, error) {
	if in == nil {
		return nil, nil
	}
	status, when, err := s.sendTime("message.schedule_at", in.ScheduleAt)
	if err != nil {
		return nil, err
	}
	p, reply, err := s.compose(ctx, c, st, *in, nil)
	if err != nil {
		return nil, err
	}
	ids, err := cleanAttachmentIDs(in.AttachmentIDs)
	if err != nil {
		return nil, err
	}
	return &NewMessage{JobID: jobID, AppID: appID, SenderID: c.UserID, TemplateID: in.TemplateID, Subject: p.Subject, Body: p.Body,
		ReplyTo: reply, Company: st.Company, JobTitle: st.JobTitle, Status: status, ScheduledAt: when, AttachmentIDs: ids}, nil
}
