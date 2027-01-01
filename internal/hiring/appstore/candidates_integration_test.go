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

// TestCandidatesIntegration edits, moves, copies and deletes candidates against a real database. See
// TestPipelineIntegration for the two connections it needs.
func TestCandidatesIntegration(t *testing.T) {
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
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		scan(sql, args, &n)
		return n
	}
	var owner, co, job1, job2 string
	scan(`INSERT INTO accounts.users (email, password_hash) VALUES ('cand-1@example.test', 'x') RETURNING id::text`, nil, &owner)
	scan(`INSERT INTO accounts.organizations (owner_user_id, legal_name, company_role_id) VALUES ($1::uuid, 'CAN Ltd', gen_random_uuid()) RETURNING id::text`, []any{owner}, &co)
	t.Cleanup(func() {
		for _, q := range []string{"app_offers", "app_job_moves", "app_events", "app_messages", "email_outbox", "reapply_blocks", "app_audit_events", "application_files",
			"applications", "app_job_stages", "job_applicant_counts", "job_postings"} {
			_, _ = admin.Exec(ctx, `DELETE FROM hiring.`+q+` WHERE tenant_id = $1::uuid`, co)
		}
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.organizations WHERE id = $1::uuid`, co)
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.users WHERE id = $1::uuid`, owner)
	})
	newJob := func(n int, title string) string {
		var id string
		scan(`INSERT INTO hiring.job_postings (tenant_id, created_by, job_number, public_id, status, title)
			VALUES ($1::uuid, $2::uuid, $3::int, 'can-'||$3::int, 'published', $4) RETURNING id::text`, []any{co, owner, n, title}, &id)
		return id
	}
	job1, job2 = newJob(1, "Engineer"), newJob(2, "Designer")
	st := &appstore.Store{DB: app, Region: "uk"}
	stagesOf := func(job string) map[string]string {
		stages, err := st.Stages(ctx, co, job)
		must(err)
		kind := map[string]string{}
		for _, s := range stages {
			kind[s.Kind] = s.ID
		}
		return kind
	}
	k1, k2 := stagesOf(job1), stagesOf(job2)
	newApp := func(job, email string) string {
		var id string
		scan(`INSERT INTO hiring.applications
			(tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country, candidate_market, status,
			 notice_version, notice_acknowledged_at, retention_until, lawful_basis, collection_purpose, answers, stage_id)
			VALUES ($1::uuid, $2::uuid, gen_random_uuid(), 1, 'Ada Lovelace', $3, 'GB', 'UK', 'in_review', 'v1', now(), now() + interval '1 year',
			        'consent', 'hiring', jsonb_build_object('q_name', 'Ada Lovelace', 'q_email', $3::text, 'q_phone', '+447700900001'),
			        (SELECT id FROM hiring.app_job_stages WHERE job_id = $2::uuid AND kind = 'interview'))
			RETURNING id::text`, []any{co, job, email}, &id)
		_, err := admin.Exec(ctx, `INSERT INTO hiring.job_applicant_counts (job_id, tenant_id, applicant_count, new_applicant_count)
			VALUES ($1::uuid, $2::uuid, 1, 1) ON CONFLICT (job_id) DO UPDATE SET applicant_count = hiring.job_applicant_counts.applicant_count + 1,
			new_applicant_count = hiring.job_applicant_counts.new_applicant_count + 1`, job, co)
		must(err)
		return id
	}
	counts := func(job string) (int, int) {
		var all, fresh int
		scan(`SELECT applicant_count, new_applicant_count FROM hiring.job_applicant_counts WHERE job_id = $1::uuid`, []any{job}, &all, &fresh)
		return all, fresh
	}
	listed := func(job string) []string {
		items, _, err := st.List(ctx, co, job, applications.StoreListQuery{ActorID: owner, Limit: 50})
		must(err)
		ids := []string{}
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	now := time.Now().UTC().Truncate(time.Microsecond)

	// ---- edit ----
	a := newApp(job1, "ada@x.test")
	newApp(job1, "taken@x.test")
	edit := func(f applications.CandidateFields) ([]applications.FieldChange, error) {
		return st.EditCandidate(ctx, co, applications.EditChange{JobID: job1, AppID: a, ActorID: owner, Fields: f,
			NameQuestion: "q_name", EmailQuestion: "q_email", PhoneQuestion: "q_phone"})
	}
	changes, err := edit(applications.CandidateFields{Name: "Ada King", Email: "ada@x.test", Phone: ""})
	must(err)
	if len(changes) != 2 || changes[0].Field != "name" || changes[1].Field != "phone" || changes[1].From != "+447700900001" {
		t.Fatalf("changes: %+v", changes)
	}
	var name, answers string
	scan(`SELECT candidate_name, answers::text FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &name, &answers)
	if name != "Ada King" || !strings.Contains(answers, `"q_name": "Ada King"`) || strings.Contains(answers, "q_phone") {
		t.Errorf("edited: %s %s", name, answers)
	}
	if n := count(`SELECT count(*) FROM hiring.app_events WHERE application_id = $1::uuid AND type = 'candidate_edited'`, a); n != 1 {
		t.Errorf("edit events: %d", n)
	}
	if changes, err = edit(applications.CandidateFields{Name: "Ada King", Email: "ada@x.test"}); err != nil || len(changes) != 0 {
		t.Errorf("no change: %v %v", changes, err)
	}
	if _, err = edit(applications.CandidateFields{Name: "Ada King", Email: "taken@x.test"}); !errors.Is(err, applications.ErrEmailTaken) {
		t.Errorf("taken email: %v", err)
	}

	// ---- move, and undo ----
	scan(`INSERT INTO hiring.application_files (id, tenant_id, job_id, application_id, retention_until, question_id, original_filename, content_type,
		declared_size_bytes, size_bytes, sha256, status, lawful_basis, collection_purpose)
		VALUES (gen_random_uuid(), $1::uuid, $3::uuid, $2::uuid, now() + interval '1 year', 'cv', 'cv.pdf', 'application/pdf', 1, 1, 'x', 'claimed', 'consent', 'hiring') RETURNING 1`,
		[]any{co, a, job1}, new(int))
	_, err = st.QueueMessage(ctx, co, &applications.NewMessage{JobID: job1, AppID: a, SenderID: owner, Subject: "s", Body: "b", Company: "CAN",
		ReplyTo: "jobs@can.test", Status: applications.MsgScheduled, ScheduledAt: now.Add(time.Hour)})
	must(err)
	move := applications.JobChange{AppID: a, FromJobID: job1, ToJobID: job2, ActorID: owner, FromJob: "Engineer", ToJob: "Designer", Now: now}
	must(st.ChangeJob(ctx, co, move))
	if l1, l2 := listed(job1), listed(job2); len(l1) != 1 || len(l2) != 1 || l2[0] != a {
		t.Fatalf("after the move: %v %v", l1, l2)
	}
	var stage string
	scan(`SELECT stage_id::text FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &stage)
	if stage != k2["applied"] {
		t.Errorf("lands in Applied: %s", stage)
	}
	if n := count(`SELECT count(*) FROM hiring.app_messages WHERE application_id = $1::uuid AND job_id = $2::uuid`, a, job2); n != 1 {
		t.Errorf("emails follow: %d", n)
	}
	if n := count(`SELECT count(*) FROM hiring.app_events WHERE application_id = $1::uuid AND job_id <> $2::uuid`, a, job2); n != 0 {
		t.Errorf("timeline follows: %d left behind", n)
	}
	if n := count(`SELECT count(*) FROM hiring.application_files WHERE application_id = $1::uuid AND job_id = $2::uuid`, a, job1); n != 1 {
		t.Errorf("files stay where they are kept: %d", n)
	}
	if all, _ := counts(job1); all != 1 {
		t.Errorf("job 1 count: %d", all)
	}
	if all, _ := counts(job2); all != 1 {
		t.Errorf("job 2 count: %d", all)
	}
	cs, err := st.CandidateState(ctx, co, job2, a)
	must(err)
	if cs.Move == nil || cs.Move.FromJobID != job1 || cs.Move.MovedBy != owner {
		t.Fatalf("move kept: %+v", cs.Move)
	}
	if err = st.UndoJobChange(ctx, co, applications.UndoJob{AppID: a, JobID: job2, FromJobID: job1, ActorID: owner, MovedAt: now.Add(-time.Second), Now: now}); !errors.Is(err, applications.ErrNothingToUndo) {
		t.Errorf("another move: %v", err)
	}
	must(st.UndoJobChange(ctx, co, applications.UndoJob{AppID: a, JobID: job2, FromJobID: job1, ActorID: owner, MovedAt: cs.Move.MovedAt, Now: now,
		FromJob: "Engineer", ToJob: "Designer"}))
	var status string
	scan(`SELECT stage_id::text, status FROM hiring.applications WHERE id = $1::uuid AND job_id = $2::uuid`, []any{a, job1}, &stage, &status)
	if stage != k1["interview"] || status != "in_review" {
		t.Errorf("back: %s %s", stage, status)
	}
	if n := count(`SELECT count(*) FROM hiring.app_job_moves WHERE application_id = $1::uuid`, a); n != 0 {
		t.Errorf("move row stays: %d", n)
	}

	// A disqualified candidate is reopened in the other job; Undo disqualifies them again, with their block.
	hmac := strings.Repeat("cd", 32)
	must(st.ApplyChange(ctx, co, &applications.Change{AppID: a, JobID: job1, ActorID: owner, From: "in_review", To: "rejected", Note: "why", Now: now,
		RetentionMonths: 1, StageID: k1["disqualified"], Reason: "not_qualified", Block: &applications.Block{EmailHMAC: hmac, Until: now.AddDate(0, 6, 0)},
		Email: &apply.OutboxEmail{Kind: "application_rejected", Recipient: "ada@x.test", Data: map[string]any{}}}))
	var decided time.Time
	scan(`SELECT retention_until FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &decided)
	move.Now, move.EmailHMAC = now.Add(time.Minute), hmac
	must(st.ChangeJob(ctx, co, move))
	var reason, until string
	scan(`SELECT status, COALESCE(disqualify_reason, ''), retention_until::text FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &status, &reason, &until)
	if status != "received" || reason != "" {
		t.Errorf("reopened by the move: %s %q", status, reason)
	}
	if n := count(`SELECT count(*) FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid`, co); n != 0 {
		t.Errorf("block lifted: %d", n)
	}
	if n := count(`SELECT count(*) FROM hiring.email_outbox WHERE application_id = $1::uuid`, a); n != 0 {
		t.Errorf("rejection email stopped: %d", n)
	}
	cs, err = st.CandidateState(ctx, co, job2, a)
	must(err)
	must(st.UndoJobChange(ctx, co, applications.UndoJob{AppID: a, JobID: job2, FromJobID: job1, ActorID: owner, MovedAt: cs.Move.MovedAt, Now: now, EmailHMAC: hmac}))
	var back time.Time
	scan(`SELECT status, COALESCE(disqualify_reason, ''), stage_id::text, retention_until FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &status, &reason, &stage, &back)
	if status != "rejected" || reason != "not_qualified" || stage != k1["disqualified"] || !back.Equal(decided) {
		t.Errorf("disqualified again: %s %q %s %v (want %v)", status, reason, stage, back, decided)
	}
	if n := count(`SELECT count(*) FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid`, co); n != 1 {
		t.Errorf("block back: %d", n)
	}

	// Already in the other job.
	b := newApp(job1, "bea@x.test")
	newApp(job2, "BEA@x.test")
	if err = st.ChangeJob(ctx, co, applications.JobChange{AppID: b, FromJobID: job1, ToJobID: job2, ActorID: owner, Now: now}); !errors.Is(err, applications.ErrAlreadyApplied) {
		t.Errorf("move into a job they applied to: %v", err)
	}
	if _, err = st.CopyFiles(ctx, co, job1, b, job2); !errors.Is(err, applications.ErrAlreadyApplied) {
		t.Errorf("copy into a job they applied to: %v", err)
	}

	// A stage that only deleted applications are in can go; they wait in Applied.
	var custom string
	scan(`INSERT INTO hiring.app_job_stages (tenant_id, job_id, key, name, kind, position)
		VALUES ($1::uuid, $2::uuid, 'take_home', 'Take-home', 'custom', 90) RETURNING id::text`, []any{co, job1}, &custom)
	gone1 := newApp(job1, "gone@x.test")
	_, err = admin.Exec(ctx, `UPDATE hiring.applications SET stage_id = $2::uuid WHERE id = $1::uuid`, gone1, custom)
	must(err)
	must(st.TrashApplication(ctx, co, applications.TrashChange{JobID: job1, AppID: gone1, ActorID: owner, Now: now}))
	must(st.DeleteStage(ctx, co, job1, custom, owner))
	// Nor does the list of candidates across jobs show them.
	page, err := st.ListCandidates(ctx, co, applications.CandidateStoreQuery{VisibleJobs: []string{job1, job2}, Tab: applications.TabAll,
		Sort: applications.SortNewest, ActorID: owner, Limit: 50})
	must(err)
	for _, it := range page.Items {
		if it.ApplicationID == gone1 {
			t.Errorf("a deleted candidate is listed across jobs")
		}
	}
	scan(`SELECT stage_id::text FROM hiring.applications WHERE id = $1::uuid`, []any{gone1}, &stage)
	if stage != k1["applied"] {
		t.Errorf("deleted application's stage: %s", stage)
	}

	// An offer made after the service looked still stops a move and a delete.
	scan(`INSERT INTO hiring.app_offers (tenant_id, job_id, application_id, title, body, status)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'Offer', 'b', 'draft') RETURNING 1`, []any{co, job1, b}, new(int))
	_, _ = admin.Exec(ctx, `DELETE FROM hiring.applications WHERE job_id = $1::uuid AND lower(candidate_email) = 'bea@x.test'`, job2)
	if err = st.ChangeJob(ctx, co, applications.JobChange{AppID: b, FromJobID: job1, ToJobID: job2, ActorID: owner, Now: now}); !errors.Is(err, applications.ErrOfferLive) {
		t.Errorf("move with an offer: %v", err)
	}
	if err = st.TrashApplication(ctx, co, applications.TrashChange{JobID: job1, AppID: b, ActorID: owner, Now: now}); !errors.Is(err, applications.ErrOfferLive) {
		t.Errorf("delete with an offer: %v", err)
	}

	// ---- copy ----
	files, err := st.CopyFiles(ctx, co, job1, a, job2)
	must(err)
	if len(files) != 1 || files[0].JobID != job1 || files[0].Size != 1 {
		t.Fatalf("files to copy: %+v", files)
	}
	files[0].NewID = "00000000-0000-4000-8000-0000000000c1"
	copyID := "00000000-0000-4000-8000-0000000000c0"
	must(st.CopyApplication(ctx, co, applications.CopyChange{AppID: a, FromJobID: job1, ToJobID: job2, ActorID: owner, NewID: copyID, Now: now, Files: files}))
	var copiedBy string
	scan(`SELECT status, stage_id::text, copied_by::text, candidate_name FROM hiring.applications WHERE id = $1::uuid AND job_id = $2::uuid`,
		[]any{copyID, job2}, &status, &stage, &copiedBy, &name)
	if status != "received" || stage != k2["applied"] || copiedBy != owner || name != "Ada King" {
		t.Errorf("copy: %s %s %s %s", status, stage, copiedBy, name)
	}
	if n := count(`SELECT count(*) FROM hiring.application_files WHERE application_id = $1::uuid AND job_id = $2::uuid`, copyID, job2); n != 1 {
		t.Errorf("copied files: %d", n)
	}
	if n := count(`SELECT count(*) FROM hiring.app_events WHERE application_id = $1::uuid AND type <> 'copied_in'`, copyID); n != 0 {
		t.Errorf("nothing the team added: %d", n)
	}
	if n := count(`SELECT count(*) FROM hiring.applications WHERE id = $1::uuid AND job_id = $2::uuid`, a, job1); n != 1 {
		t.Errorf("the original stays")
	}

	// ---- delete and restore ----
	_, fresh := counts(job2)
	must(st.TrashApplication(ctx, co, applications.TrashChange{JobID: job2, AppID: copyID, ActorID: owner, Now: now}))
	for _, id := range listed(job2) {
		if id == copyID {
			t.Errorf("deleted, still listed")
		}
	}
	if _, f := counts(job2); f != fresh-1 {
		t.Errorf("new count: %d, was %d", f, fresh)
	}
	if _, err = st.CandidateState(ctx, co, job2, copyID); !errors.Is(err, appstore.ErrNotFound) {
		t.Errorf("deleted, still found: %v", err)
	}
	var gone time.Time
	scan(`SELECT retention_until FROM hiring.applications WHERE id = $1::uuid`, []any{copyID}, &gone)
	if gone.After(now.Add(applications.DeleteKeep)) {
		t.Errorf("erased within 30 days: %v", gone)
	}
	due, err := st.DueApplications(ctx, co, now.Add(applications.DeleteKeep+time.Hour), 10)
	must(err)
	var found bool
	for _, d := range due {
		if d.ID == copyID {
			found = d.Deleted && len(d.FileJobIDs) == 1 && d.FileJobIDs[0] == job2
		}
	}
	if !found {
		t.Errorf("due for erasure: %+v", due)
	}
	// They apply again while deleted: the restore is refused, until that one goes.
	again := newApp(job2, "ada@x.test")
	if err = st.RestoreApplication(ctx, co, applications.TrashChange{JobID: job2, AppID: copyID, ActorID: owner, Now: now}); !errors.Is(err, applications.ErrAlreadyApplied) {
		t.Errorf("restore over a new application: %v", err)
	}
	_, err = admin.Exec(ctx, `DELETE FROM hiring.app_events WHERE application_id = $1::uuid`, again)
	must(err)
	_, err = admin.Exec(ctx, `DELETE FROM hiring.applications WHERE id = $1::uuid`, again)
	must(err)
	if err = st.RestoreApplication(ctx, co, applications.TrashChange{JobID: job2, AppID: copyID, ActorID: "00000000-0000-4000-8000-000000000999", Now: now, OnlyOwn: true}); !errors.Is(err, applications.ErrNotDeleted) {
		t.Errorf("restore of somebody else's delete: %v", err)
	}
	must(st.RestoreApplication(ctx, co, applications.TrashChange{JobID: job2, AppID: copyID, ActorID: owner, Now: now}))
	var restored time.Time
	scan(`SELECT retention_until FROM hiring.applications WHERE id = $1::uuid AND deleted_at IS NULL`, []any{copyID}, &restored)
	if !restored.After(gone) {
		t.Errorf("date back: %v", restored)
	}
	if err = st.RestoreApplication(ctx, co, applications.TrashChange{JobID: job2, AppID: copyID, ActorID: owner, Now: now}); !errors.Is(err, applications.ErrNotDeleted) {
		t.Errorf("restore twice: %v", err)
	}
}
