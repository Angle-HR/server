package applications

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/rbac"
)

type fakeMail struct {
	MessageStore
	tmpl    *Template
	reply   string
	queued  []*NewMessage
	quota   bool
	changes int
	written TemplateInput
}

func (f *fakeMail) Template(_ context.Context, _, _, id string) (*Template, error) {
	if f.tmpl == nil || f.tmpl.ID != id {
		return nil, ErrNotFound
	}
	return f.tmpl, nil
}
func (f *fakeMail) ReplyTo(context.Context, string) (string, error) { return f.reply, nil }
func (f *fakeMail) QueueMessage(_ context.Context, _ string, m *NewMessage) (*Message, error) {
	if f.quota {
		return nil, ErrQuota
	}
	f.queued = append(f.queued, m)
	return &Message{ID: "m1", Subject: m.Subject, Body: m.Body, Status: m.Status, ScheduledAt: m.ScheduledAt}, nil
}
func (f *fakeMail) CreateTemplate(_ context.Context, _, _ string, in TemplateInput) (*Template, error) {
	f.written = in
	return &Template{ID: "t", Name: in.Name, Subject: in.Subject, Body: in.Body}, nil
}
func (f *fakeMail) UpdateTemplate(_ context.Context, _, _, id string, in TemplateInput) (*Template, error) {
	f.written = in
	return &Template{ID: id, Name: in.Name, Subject: in.Subject, Body: in.Body}, nil
}
func (f *fakeMail) Templates(context.Context, string, string) ([]Template, error) { return nil, nil }
func (f *fakeMail) SetReplyTo(context.Context, string, string, string) error      { return nil }

func mailSvc(t *testing.T) (*Service, *fakeStore, *fakeMail) {
	t.Helper()
	s, st := newSvc(t, "")
	f := &fakeMail{tmpl: &Template{ID: "99999999-9999-4999-8999-999999999999", Subject: "Hello {{candidate_name}}", Body: "Hi {{ candidate_name }},\n\nAbout {{job_title}} at {{company}}.\n\n{{sender_name}}"}, reply: "jobs@acme.test"}
	s.Mail = f
	return s, st, f
}

func TestRenderFillsPlaceholdersInOnePass(t *testing.T) {
	got := Render("Hi {{candidate_name}} / {{ job_title }}", map[string]string{"candidate_name": "{{job_title}}", "job_title": "Engineer"})
	if got != "Hi {{job_title}} / Engineer" {
		t.Errorf("a value must not add a placeholder: %q", got)
	}
}

func TestSendMessageGoesToTheCandidateWithPlaceholdersFilled(t *testing.T) {
	s, _, f := mailSvc(t)
	m, err := s.SendMessage(context.Background(), decider(), job, app, MessageInput{TemplateID: f.tmpl.ID})
	if err != nil {
		t.Fatal(err)
	}
	q := f.queued[0]
	if q.Subject != "Hello Ada" || !strings.Contains(q.Body, "About Engineer at Acme.") || !strings.Contains(q.Body, "the hiring team") {
		t.Errorf("rendered %+v", q)
	}
	if q.ReplyTo != "jobs@acme.test" || q.Company != "Acme" || q.Status != MsgQueued || !q.Enforce || q.AppID != app || q.SenderID != owner {
		t.Errorf("queued %+v", q)
	}
	if m.Status != MsgQueued {
		t.Errorf("status %s", m.Status)
	}
}

func TestSendMessageOverridesAndValidates(t *testing.T) {
	s, _, f := mailSvc(t)
	ctx := context.Background()
	if _, err := s.SendMessage(ctx, decider(), job, app, MessageInput{TemplateID: f.tmpl.ID, Subject: "Custom"}); err != nil || f.queued[0].Subject != "Custom" {
		t.Errorf("subject override: %v %+v", err, f.queued)
	}
	for name, in := range map[string]MessageInput{
		"nothing":             {},
		"unknown template":    {TemplateID: "11111111-1111-4111-8111-111111111112"},
		"unknown placeholder": {Subject: "x", Body: "Hi {{ssn}}"},
		"long subject":        {Subject: strings.Repeat("a", MaxSubject+1), Body: "x"},
	} {
		if _, err := s.SendMessage(ctx, decider(), job, app, in); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSchedulingWindow(t *testing.T) {
	s, _, f := mailSvc(t)
	now := s.now()
	ok := now.Add(2 * time.Hour)
	if m, err := s.SendMessage(context.Background(), decider(), job, app, MessageInput{Subject: "s", Body: "b", ScheduleAt: &ok}); err != nil || m.Status != MsgScheduled || f.queued[0].Enforce != true {
		t.Fatalf("scheduled: %+v %v", m, err)
	}
	for _, at := range []time.Time{now, now.Add(30 * time.Second), now.AddDate(0, 0, MaxScheduleDays+1)} {
		at := at
		if _, err := s.SendMessage(context.Background(), decider(), job, app, MessageInput{Subject: "s", Body: "b", ScheduleAt: &at}); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%v: %v", at, err)
		}
	}
}

func TestOnlyDecidersEmailCandidates(t *testing.T) {
	s, _, _ := mailSvc(t)
	if _, err := s.SendMessage(context.Background(), caller(other, rbac.JobViewAssigned), job, app, MessageInput{Subject: "s", Body: "b"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("no access: %v", err)
	}
	s2, _ := newSvc(t, "interviewer")
	s2.Mail = &fakeMail{}
	if _, err := s2.SendMessage(context.Background(), caller(other, rbac.JobViewAssigned), job, app, MessageInput{Subject: "s", Body: "b"}); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("interviewer: %v", err)
	}
}

func TestWithdrawnCandidatesAreNotWrittenTo(t *testing.T) {
	s, st, _ := mailSvc(t)
	st.state.Status = StatusWithdrawn
	if _, err := s.SendMessage(context.Background(), decider(), job, app, MessageInput{Subject: "s", Body: "b"}); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("%v", err)
	}
}

func TestQuotaIsReported(t *testing.T) {
	s, _, f := mailSvc(t)
	f.quota = true
	if _, err := s.SendMessage(context.Background(), decider(), job, app, MessageInput{Subject: "s", Body: "b"}); !errors.Is(err, ErrQuota) {
		t.Errorf("%v", err)
	}
}

func TestTemplatesNeedManageAnyAndKnownPlaceholders(t *testing.T) {
	s, _, _ := mailSvc(t)
	ctx := context.Background()
	if _, err := s.CreateTemplate(ctx, decider(), TemplateInput{Name: "Rejection", Subject: "s", Body: "b"}); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("needs job.manage_any: %v", err)
	}
	admin := caller(owner, rbac.JobManageAny, rbac.JobViewAll)
	if _, err := s.CreateTemplate(ctx, admin, TemplateInput{Name: "Rejection", Subject: "About {{job_title}}",
		Body: "Dear {{first_name}}, {{ meeting_link | the link we send you }} {{sender_phone}}"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTemplate(ctx, admin, TemplateInput{Name: "Bad", Subject: "s", Body: "Dear {{ssn|you}}"}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("unknown placeholder: %v", err)
	}
	if _, err := s.CreateTemplate(ctx, admin, TemplateInput{Name: " ", Subject: "s", Body: "b"}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("blank name: %v", err)
	}
}

func TestReplyToValidation(t *testing.T) {
	s, _, _ := mailSvc(t)
	admin := caller(owner, rbac.JobManageAny)
	for _, bad := range []string{"not an email", "Eve <eve@x.test>", "a@b.test\r\nBcc: x@y.test"} {
		if _, err := s.SetReplyTo(context.Background(), admin, bad); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if got, err := s.SetReplyTo(context.Background(), admin, ""); err != nil || got != "" {
		t.Errorf("clear: %q %v", got, err)
	}
	if _, err := s.SetReplyTo(context.Background(), admin, "jobs@acme.test"); err != nil {
		t.Error(err)
	}
}

func TestDecisionCarriesAMessageInsteadOfTheStandardEmail(t *testing.T) {
	s, st, f := mailSvc(t)
	st.state.Status = StatusInReview
	if _, err := s.SetStatus(context.Background(), decider(), job, app, StatusInput{Status: StatusRejected, Reason: "not_a_fit",
		Message: &MessageInput{Subject: "Update on {{job_title}}", Body: "Dear {{candidate_name}}, no."}}); err != nil {
		t.Fatal(err)
	}
	ch := st.changes[0]
	if ch.Email != nil || ch.Message == nil || ch.Message.Subject != "Update on Engineer" || ch.Message.Enforce {
		t.Errorf("change %+v message %+v", ch, ch.Message)
	}
	_ = f
	// no message: the standard email stays
	if _, err := s.SetStatus(context.Background(), decider(), job, app, StatusInput{Status: StatusRejected}); err != nil {
		t.Fatal(err)
	}
	if last := st.changes[len(st.changes)-1]; last.Email == nil || last.Message != nil {
		t.Errorf("standard email expected: %+v", last)
	}
	// not with a plain move to in_review
	st.state.Status = StatusReceived
	if _, err := s.SetStatus(context.Background(), decider(), job, app, StatusInput{Status: StatusInReview, Message: &MessageInput{Subject: "s", Body: "b"}}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("message with a non-final status: %v", err)
	}
	// a decision message can wait, within the same window as any other
	at := s.now().Add(time.Hour)
	st.state.Status = StatusInReview
	if _, err := s.SetStatus(context.Background(), decider(), job, app, StatusInput{Status: StatusHired, Message: &MessageInput{Subject: "s", Body: "b", ScheduleAt: &at}}); err != nil {
		t.Fatal(err)
	}
	if m := st.changes[len(st.changes)-1].Message; m == nil || m.Status != MsgScheduled || !m.ScheduledAt.Equal(at) {
		t.Errorf("scheduled decision message: %+v", m)
	}
	past := s.now().Add(-time.Hour)
	if _, err := s.SetStatus(context.Background(), decider(), job, app, StatusInput{Status: StatusHired, Message: &MessageInput{Subject: "s", Body: "b", ScheduleAt: &past}}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("a decision message in the past: %v", err)
	}
}

func TestSilentDecisionsSendNothing(t *testing.T) {
	s, st, _ := mailSvc(t)
	ctx, no := context.Background(), false
	st.state.Status = StatusInReview
	if _, err := s.SetStatus(ctx, decider(), job, app, StatusInput{Status: StatusRejected, Notify: &no}); err != nil {
		t.Fatal(err)
	}
	st.state.Status, st.state.Review = StatusFlagged, &ReviewState{Open: true, OpenedBy: owner}
	if _, err := s.Review(ctx, decider(), job, app, ReviewInput{Decision: DecisionReject, Notify: &no}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range st.changes {
		if ch.Email != nil || ch.Message != nil {
			t.Errorf("emailed: %+v", ch)
		}
	}
	if len(st.changes) != 2 {
		t.Errorf("%d changes", len(st.changes))
	}
	msg := &MessageInput{Subject: "s", Body: "b"}
	if _, err := s.SetStatus(ctx, decider(), job, app, StatusInput{Status: StatusRejected, Notify: &no, Message: msg}); err == nil {
		t.Error("no email and a message contradict each other")
	}
}

func TestFillUsesValuesThenFallbacks(t *testing.T) {
	s, st, _ := mailSvc(t)
	st.state.Name = "Ada King Lovelace"
	send := func(body string) (string, error) {
		p, err := s.PreviewMessage(context.Background(), decider(), job, app, MessageInput{Subject: "s", Body: body})
		if err != nil {
			return "", err
		}
		return p.Body, nil
	}
	for body, want := range map[string]string{
		"Hi {{first_name}} {{last_name}} ({{full_name}})":          "Hi Ada King Lovelace (Ada King Lovelace)",
		"{{ company_name }} / {{company}}":                         "Acme / Acme",
		"Join at {{meeting_link|the link we send you}}":            "Join at the link we send you",
		"{{first_name|there}}":                                     "Ada",
		"{{privacy_notice_link}}":                                  "https://x.test/j/abc/privacy",
		"Bye\n{{sender_name}}\n{{sender_title}}\n{{company_name}}": "Bye\nthe hiring team\nAcme",
		"One\n\nTwo {{first_name}}":                                "One\n\nTwo Ada",
	} {
		if got, err := send(body); err != nil || got != want {
			t.Errorf("%q: %q %v", body, got, err)
		}
	}
	if _, err := send("Join at {{meeting_link}}"); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("a missing value must stop the email: %v", err)
	}
	st.state.Name = "{{sender_name}}"
	if got, err := send("Hi {{candidate_name}}"); err != nil || got != "Hi {{sender_name}}" {
		t.Errorf("a value must not add a placeholder: %q %v", got, err)
	}
}

func TestTemplateStagesAndVisibility(t *testing.T) {
	s, _, f := mailSvc(t)
	ctx := context.Background()
	admin := caller(owner, rbac.JobManageAny, rbac.JobViewAll)
	in := TemplateInput{Name: "n", Subject: "s", Body: "b"}
	stages, me := []string{KindInterview, KindInterview, KindOffer}, VisibleToMe
	in.Stages, in.Visibility = &stages, &me
	if _, err := s.CreateTemplate(ctx, admin, in); err != nil || len(*f.written.Stages) != 2 {
		t.Errorf("%v %+v", err, f.written)
	}
	bad, nobody := []string{"nowhere"}, "nobody"
	if _, err := s.CreateTemplate(ctx, admin, TemplateInput{Name: "n", Subject: "s", Body: "b", Stages: &bad}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("unknown stage: %v", err)
	}
	if _, err := s.CreateTemplate(ctx, admin, TemplateInput{Name: "n", Subject: "s", Body: "b", Visibility: &nobody}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("unknown visibility: %v", err)
	}
	f.tmpl.CreatedBy = other
	if _, err := s.UpdateTemplate(ctx, admin, f.tmpl.ID, in); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("somebody else's template made private: %v", err)
	}
	f.tmpl.CreatedBy = owner
	if _, err := s.UpdateTemplate(ctx, admin, f.tmpl.ID, in); err != nil {
		t.Errorf("own template made private: %v", err)
	}
}
