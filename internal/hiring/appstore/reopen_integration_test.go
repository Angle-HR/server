package appstore_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/apply"
	"github.com/Angle-HR/server/internal/hiring/appstore"
)

// TestReopenIntegration checks that undoing a decision undoes what came with it. See TestPipelineIntegration for the
// two connections it needs.
func TestReopenIntegration(t *testing.T) {
	adminURL, appURL := os.Getenv("TEST_REGIONAL_ADMIN_DB"), os.Getenv("TEST_REGIONAL_DB")
	if adminURL == "" || appURL == "" {
		t.Skip("TEST_REGIONAL_ADMIN_DB and TEST_REGIONAL_DB are not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	scan := func(sql string, args []any, dst ...any) {
		t.Helper()
		must(admin.QueryRow(ctx, sql, args...).Scan(dst...))
	}
	var owner, mate, co, co2, job string
	scan(`INSERT INTO accounts.users (email, password_hash) VALUES ('reo-1@example.test', 'x') RETURNING id::text`, nil, &owner)
	scan(`INSERT INTO accounts.users (email, password_hash) VALUES ('reo-2@example.test', 'x') RETURNING id::text`, nil, &mate)
	const newCo = `INSERT INTO accounts.organizations (owner_user_id, legal_name, company_role_id) VALUES ($1::uuid, 'REO Ltd', gen_random_uuid()) RETURNING id::text`
	scan(newCo, []any{owner}, &co)
	scan(newCo, []any{mate}, &co2)
	t.Cleanup(func() {
		for _, q := range []string{"app_events", "app_messages", "email_outbox", "reapply_blocks", "applications", "app_job_stages", "job_applicant_counts", "job_postings"} {
			_, _ = admin.Exec(ctx, `DELETE FROM hiring.`+q+` WHERE tenant_id = $1::uuid`, co)
		}
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.organizations WHERE id IN ($1::uuid, $2::uuid)`, co, co2)
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.users WHERE id IN ($1::uuid, $2::uuid)`, owner, mate)
	})
	scan(`INSERT INTO hiring.job_postings (tenant_id, created_by, job_number, public_id, status, title)
		VALUES ($1::uuid, $2::uuid, 1, 'reo-1', 'published', 'Engineer') RETURNING id::text`, []any{co, owner}, &job)
	newApp := func(email string) string {
		var id string
		scan(`INSERT INTO hiring.applications
			(tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country, candidate_market, status,
			 notice_version, notice_acknowledged_at, retention_until, lawful_basis, collection_purpose)
			VALUES ($1::uuid, $2::uuid, gen_random_uuid(), 1, 'Ada', $3, 'GB', 'UK', 'in_review', 'v1', now(), now() + interval '1 year', 'consent', 'hiring')
			RETURNING id::text`, []any{co, job, email}, &id)
		return id
	}
	st := &appstore.Store{DB: app, Region: "uk"}
	stages, err := st.Stages(ctx, co, job)
	must(err)
	kind := map[string]string{}
	for _, s := range stages {
		kind[s.Kind] = s.ID
	}
	now, hmac := time.Now().UTC().Truncate(time.Microsecond), strings.Repeat("ab", 32)
	reject := func(id string, m *applications.NewMessage, e *apply.OutboxEmail) {
		t.Helper()
		must(st.ApplyChange(ctx, co, &applications.Change{AppID: id, JobID: job, ActorID: owner, From: "in_review", To: "rejected", Note: "n", Now: now,
			RetentionMonths: 1, StageID: kind["disqualified"], Reason: "not_qualified", Block: &applications.Block{EmailHMAC: hmac, Until: now.AddDate(0, 6, 0)}, Message: m, Email: e}))
	}
	reopen := func(id, from, to, stage string, r applications.Reopen) error {
		return st.ApplyChange(ctx, co, &applications.Change{AppID: id, JobID: job, ActorID: owner, From: from, To: to, Now: now, RetentionMonths: 1, StageID: stage, Reopen: &r})
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		scan(sql, args, &n)
		return n
	}
	message := func(id string) *applications.NewMessage {
		return &applications.NewMessage{JobID: job, AppID: id, SenderID: owner, Subject: "s", Body: "b", Company: "REO", ReplyTo: "jobs@reo.test",
			Status: applications.MsgScheduled, ScheduledAt: now.Add(time.Hour)}
	}

	a := newApp("Ada@x.test")
	var before time.Time
	scan(`SELECT retention_until FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &before)
	scan(`INSERT INTO hiring.application_files (id, tenant_id, job_id, application_id, retention_until, question_id, original_filename, content_type,
		declared_size_bytes, size_bytes, sha256, status, lawful_basis, collection_purpose)
		VALUES (gen_random_uuid(), $1::uuid, $4::uuid, $2::uuid, $3, 'cv', 'cv.pdf', 'application/pdf', 1, 1, 'x', 'claimed', 'consent', 'hiring') RETURNING 1`,
		[]any{co, a, before, job}, new(int))
	// An email written apart from the decision is none of its business.
	other, err := st.QueueMessage(ctx, co, message(a))
	must(err)
	reject(a, message(a), nil)

	var until time.Time
	scan(`SELECT retention_until FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &until)
	if !until.Before(before) {
		t.Fatalf("the decision pulls the date forward: %v -> %v", before, until)
	}
	if err = st.ApplyChange(ctx, co, &applications.Change{AppID: a, JobID: job, ActorID: owner, From: "rejected", To: "in_review", Now: now}); !errors.Is(err, applications.ErrStale) {
		t.Fatalf("a decided application changes only when it is reopened: %v", err)
	}
	must(reopen(a, "rejected", "in_review", kind["interview"], applications.Reopen{EmailHMAC: hmac}))
	if err = reopen(a, "rejected", "in_review", kind["interview"], applications.Reopen{}); !errors.Is(err, applications.ErrStale) {
		t.Fatalf("reopened twice: %v", err)
	}
	var files time.Time
	var status, stage, leftover string
	scan(`SELECT a.status, a.stage_id::text, a.retention_until, f.retention_until,
		concat(a.decided_at, a.decided_by, a.disqualify_reason, a.status_note, a.retention_before_decision)
		FROM hiring.applications a JOIN hiring.application_files f ON f.application_id = a.id WHERE a.id = $1::uuid`, []any{a}, &status, &stage, &until, &files, &leftover)
	if status != "in_review" || stage != kind["interview"] || !until.Equal(before) || !files.Equal(before) || leftover != "" {
		t.Errorf("reopened: %s %s %v %v (want %v) left %q", status, stage, until, files, before, leftover)
	}
	if n := count(`SELECT count(*) FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid`, co); n != 0 {
		t.Errorf("reapply block stays: %d", n)
	}
	msgs, err := st.Messages(ctx, co, job, a)
	must(err)
	for _, m := range msgs {
		if want := map[bool]string{true: applications.MsgScheduled, false: applications.MsgCancelled}[m.ID == other.ID]; m.Status != want {
			t.Errorf("message %+v, want %s", m, want)
		}
	}

	// Again, with the email left to go; then hired, which starts the clock again from the first date.
	reject(a, message(a), nil)
	must(reopen(a, "rejected", "hired", kind["hired"], applications.Reopen{EmailHMAC: hmac, KeepEmail: true}))
	if n := count(`SELECT count(*) FROM hiring.app_messages WHERE application_id = $1::uuid AND status = 'scheduled'`, a); n != 2 {
		t.Errorf("kept emails: %d", n)
	}
	must(reopen(a, "hired", "received", kind["applied"], applications.Reopen{}))
	scan(`SELECT retention_until FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &until)
	if !until.Equal(before) {
		t.Errorf("after two decisions the first date is back: %v, want %v", until, before)
	}

	// The standard email is dropped; the block stays while another application of the same person is rejected.
	first := job
	b := newApp("bea@x.test")
	scan(`INSERT INTO hiring.job_postings (tenant_id, created_by, job_number, public_id, status, title)
		VALUES ($1::uuid, $2::uuid, 2, 'reo-2', 'published', 'Designer') RETURNING id::text`, []any{co, owner}, &job)
	c := newApp("Bea@X.test")
	second := job
	job = first
	reject(b, nil, &apply.OutboxEmail{Kind: "application_rejected", Recipient: "bea@x.test", Data: map[string]any{}})
	job = second
	reject(c, nil, nil)
	job = first
	if n := count(`SELECT count(*) FROM hiring.email_outbox WHERE application_id = $1::uuid`, b); n != 1 {
		t.Fatalf("standard email: %d", n)
	}
	must(reopen(b, "rejected", "in_review", kind["offer"], applications.Reopen{EmailHMAC: hmac}))
	if n := count(`SELECT count(*) FROM hiring.email_outbox WHERE application_id = $1::uuid`, b); n != 0 {
		t.Errorf("standard email still waits: %d", n)
	}
	if n := count(`SELECT count(*) FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid`, co); n != 1 {
		t.Errorf("block of the other rejection: %d", n)
	}
	job = second
	must(reopen(c, "rejected", "in_review", kind["offer"], applications.Reopen{EmailHMAC: hmac}))
	if n := count(`SELECT count(*) FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid`, co); n != 0 {
		t.Errorf("block after the last one: %d", n)
	}

	// Withdrawn is the candidate's own.
	scan(`UPDATE hiring.applications SET status = 'withdrawn', decided_at = now() WHERE id = $1::uuid RETURNING 1`, []any{c}, new(int))
	if err = reopen(c, "withdrawn", "in_review", kind["offer"], applications.Reopen{}); !errors.Is(err, applications.ErrStale) {
		t.Errorf("withdrawn: %v", err)
	}

	job = first

	// Assignees keep the order they came in.
	got, err := st.SetAssignees(ctx, co, job, b, owner, []string{mate, owner})
	if err != nil || len(got) != 2 || got[0] != mate {
		t.Fatalf("assign: %v %v", got, err)
	}
	if got, err = st.SetAssignees(ctx, co, job, b, owner, []string{owner, mate}); err != nil || got[0] != mate {
		t.Errorf("unchanged: %v %v", got, err)
	}
	if _, err = st.SetAssignees(ctx, co2, job, b, mate, []string{mate}); !errors.Is(err, appstore.ErrNotFound) {
		t.Errorf("another company assigns: %v", err)
	}
	items, _, err := st.List(ctx, co, job, applications.StoreListQuery{ActorID: owner, Limit: 10})
	must(err)
	for _, it := range items {
		if it.AssigneeIDs == nil || (it.ID == b) != (len(it.AssigneeIDs) == 2) {
			t.Errorf("row %+v", it)
		}
	}
	if got, err = st.SetAssignees(ctx, co, job, b, owner, nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("clear: %v %v", got, err)
	}
	if n := count(`SELECT count(*) FROM hiring.app_events WHERE application_id = $1::uuid AND type = 'assignees_changed'`, b); n != 2 {
		t.Errorf("timeline entries: %d", n)
	}
}
