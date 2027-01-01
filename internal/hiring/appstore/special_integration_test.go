package appstore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/apply"
	"github.com/Angle-HR/server/internal/hiring/appstore"
	"github.com/Angle-HR/server/internal/hiring/retention"
	"github.com/Angle-HR/server/internal/sensitive"
	"github.com/Angle-HR/server/pkg/formschema"
)

// specialForm is a job source whose frozen form asks for every readable special category and one ordinary thing.
type specialForm struct{ appjobs.RegionalJobs }

func (specialForm) FrozenQuestions(context.Context, string, string, int) ([]formschema.FormQuestion, error) {
	out := []formschema.FormQuestion{{ID: "plain", Type: "short_text", Label: "Plain"}}
	for _, c := range []string{"health_disability", "criminal_records", "race_ethnicity", "religion_belief"} {
		out = append(out, formschema.FormQuestion{ID: c, Type: "short_text", Label: c, SpecialCategory: c})
	}
	return out, nil
}

// TestSpecialAnswersIntegration follows sealed answers from the application to their erasure. See
// TestPipelineIntegration for the two connections it needs.
func TestSpecialAnswersIntegration(t *testing.T) {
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
	scan(`INSERT INTO accounts.users (email, password_hash) VALUES ('special-1@example.test', 'x') RETURNING id::text`, nil, &owner)
	scan(`INSERT INTO accounts.organizations (owner_user_id, legal_name, company_role_id) VALUES ($1::uuid, 'SPE Ltd', gen_random_uuid()) RETURNING id::text`, []any{owner}, &co)
	t.Cleanup(func() {
		for _, q := range []string{"app_job_moves", "app_events", "email_outbox", "app_audit_events", "applications", "app_job_stages", "job_applicant_counts", "job_postings"} {
			_, _ = admin.Exec(ctx, `DELETE FROM hiring.`+q+` WHERE tenant_id = $1::uuid`, co)
		}
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.organizations WHERE id = $1::uuid`, co)
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.users WHERE id = $1::uuid`, owner)
	})
	const newJob = `INSERT INTO hiring.job_postings (tenant_id, created_by, job_number, public_id, status, title)
		VALUES ($1::uuid, $2::uuid, $3, $4, 'published', 'Engineer') RETURNING id::text`
	scan(newJob, []any{co, owner, 1, "spe-1"}, &job1)
	scan(newJob, []any{co, owner, 2, "spe-2"}, &job2)

	ring := sensitive.NewKeyring()
	must(ring.Add("uk", "v1:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))))
	answers := map[string]string{ // by category; the question has the same name
		"health_disability": `"marker-health"`, "criminal_records": `"marker-criminal"`,
		"race_ethnicity": `"marker-race"`, "religion_belief": `"marker-religion"`,
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	st := &appstore.Store{DB: app, Region: "uk", Jobs: specialForm{}}
	newApp := func(email string) string {
		t.Helper()
		var id, form string
		scan(`SELECT gen_random_uuid()::text, gen_random_uuid()::text`, nil, &id, &form)
		in := &apply.NewApplication{ID: id, JobID: job1, FormID: form, FormVersion: 1, Name: "Ada", Email: email, Country: "GB", Market: "UK",
			Answers: map[string]json.RawMessage{"plain": json.RawMessage(`"marker-plain"`)}, Status: apply.StatusReceived, Source: "direct",
			IdempotencyKey: id, IdempotencyFingerprint: "fp", NoticeVersion: "v1", NoticeAcknowledgedAt: now, SubmittedAt: now,
			LawfulBasis: "consent", CollectionPurpose: "hiring", RetentionUntil: now.AddDate(1, 0, 0),
			Confirmation: &apply.OutboxEmail{Kind: apply.EmailApplicationReceived, Recipient: email, RecipientName: "Ada", Data: map[string]any{}}}
		for category, a := range answers {
			box, err := ring.Seal("uk", []byte(a), apply.SealAAD(co, id, category))
			must(err)
			in.Sensitive = append(in.Sensitive, apply.SensitiveAnswer{QuestionID: category, Category: category,
				LegalCondition: "explicit_consent", Purpose: "why", Sealed: box})
		}
		created, err := st.InsertApplication(ctx, co, in)
		must(err)
		if !created {
			t.Fatal("not created")
		}
		return id
	}
	held := func(id string) int {
		t.Helper()
		return count(`SELECT count(*) FROM hiring_restricted.special_answers WHERE application_id = $1::uuid`, id)
	}
	audits := func(action string) int {
		t.Helper()
		return count(`SELECT count(*) FROM hiring.app_audit_events WHERE tenant_id = $1::uuid AND action = $2`, co, action)
	}
	a := newApp("ada@x.test")
	named := []string{"criminal_records", "health_disability"}
	read := applications.SpecialRead{JobID: job1, AppID: a, ActorID: owner, Categories: named, Reason: "legal_duty"}

	// Only what was asked for comes back, and it opens.
	got, err := st.SpecialAnswers(ctx, co, read)
	must(err)
	if len(got) != 2 || got[0].Category != "criminal_records" || got[1].Category != "health_disability" || got[0].Purpose != "why" {
		t.Fatalf("answers: %+v", got)
	}
	plain, err := ring.Open("uk", got[1].Sealed, apply.SealAAD(co, got[1].AppID, got[1].QuestionID))
	if err != nil || string(plain) != answers["health_disability"] {
		t.Fatalf("open: %s %v", plain, err)
	}
	// The read is recorded with its reason, and not on the candidate's timeline.
	var diff, actor string
	scan(`SELECT diff::text, actor_id::text FROM hiring.app_audit_events WHERE tenant_id = $1::uuid AND action = 'application.special_answers_viewed'`, []any{co}, &diff, &actor)
	if actor != owner || !strings.Contains(diff, `"legal_duty"`) || !strings.Contains(diff, a) || strings.Contains(diff, "marker") {
		t.Errorf("audit: %s %s", actor, diff)
	}
	if n := count(`SELECT count(*) FROM hiring.app_events WHERE application_id = $1::uuid AND type <> 'applied'`, a); n != 0 {
		t.Errorf("timeline entries: %d", n)
	}
	needs := read
	needs.Reason, needs.Adjustments, needs.Categories = "", true, []string{"health_disability"}
	if got, err = st.SpecialAnswers(ctx, co, needs); err != nil || len(got) != 1 || audits("application.adjustments_viewed") != 1 || audits("application.special_answers_viewed") != 1 {
		t.Errorf("needs: %d %v", len(got), err)
	}
	totals, err := st.JobSpecialAnswers(ctx, co, applications.SpecialTotals{JobID: job1, ActorID: owner, Categories: []string{"race_ethnicity", "religion_belief"}})
	if err != nil || len(totals) != 2 || audits("application.special_answers_summarized") != 1 {
		t.Errorf("totals: %d %v", len(totals), err)
	}

	// Another job, another company: nothing, and nothing recorded.
	wrong := read
	wrong.JobID = job2
	if _, err = st.SpecialAnswers(ctx, co, wrong); !errors.Is(err, applications.ErrNotFound) {
		t.Errorf("other job: %v", err)
	}
	if _, err = st.SpecialAnswers(ctx, job2, read); !errors.Is(err, applications.ErrNotFound) {
		t.Errorf("other company: %v", err)
	}
	if n := audits("application.special_answers_viewed"); n != 1 {
		t.Errorf("reads recorded: %d", n)
	}

	// No other way out of the store gives a sealed answer, by value or by category.
	detail, err := st.Open(ctx, co, applications.OpenInput{JobID: job1, AppID: a, ActorID: owner})
	must(err)
	list, _, err := st.List(ctx, co, job1, applications.StoreListQuery{Limit: 10})
	must(err)
	export, err := st.Export(ctx, co, applications.ExportInput{JobID: job1, ActorID: owner, AppIDs: []string{a}, Format: "json"})
	must(err)
	var stored, mail string
	scan(`SELECT answers::text FROM hiring.applications WHERE id = $1::uuid`, []any{a}, &stored)
	scan(`SELECT to_jsonb(o)::text FROM hiring.email_outbox o WHERE application_id = $1::uuid`, []any{a}, &mail)
	if !strings.Contains(stored, "marker-plain") || len(list) != 1 || len(export) != 1 {
		t.Fatalf("the checks below look at nothing: %s %d %d", stored, len(list), len(export))
	}
	for name, v := range map[string]any{"detail": detail, "list": list, "export": export, "stored answers": stored, "email": mail} {
		raw, err := json.Marshal(v)
		must(err)
		for category, answer := range answers {
			if s := string(raw); strings.Contains(s, strings.Trim(answer, `"`)) || strings.Contains(s, category) {
				t.Errorf("%s holds %s: %s", name, category, s)
			}
		}
	}

	// A deleted candidate's answers cannot be read or counted, until they are restored.
	must(st.TrashApplication(ctx, co, applications.TrashChange{JobID: job1, AppID: a, ActorID: owner, Now: now}))
	if _, err = st.SpecialAnswers(ctx, co, read); !errors.Is(err, applications.ErrNotFound) {
		t.Errorf("deleted: %v", err)
	}
	if totals, err = st.JobSpecialAnswers(ctx, co, applications.SpecialTotals{JobID: job1, ActorID: owner, Categories: []string{"race_ethnicity"}}); err != nil || len(totals) != 0 {
		t.Errorf("deleted, counted: %d %v", len(totals), err)
	}
	must(st.RestoreApplication(ctx, co, applications.TrashChange{JobID: job1, AppID: a, ActorID: owner, Now: now}))

	// A move keeps what the new job declares and erases the rest, for good.
	move := applications.JobChange{AppID: a, FromJobID: job1, ToJobID: job2, ActorID: owner, Now: now, DeclaredCategories: []string{"health_disability"}}
	must(st.ChangeJob(ctx, co, move))
	if n := held(a); n != 1 {
		t.Errorf("held after the move: %d", n)
	}
	if got, err = st.SpecialAnswers(ctx, co, applications.SpecialRead{JobID: job2, AppID: a, ActorID: owner, Categories: named, Reason: "r"}); err != nil || len(got) != 1 || got[0].Category != "health_disability" {
		t.Errorf("read in the new job: %+v %v", got, err)
	}
	if n := audits("application.special_answers_erased"); n != 1 {
		t.Errorf("erasure recorded: %d", n)
	}
	must(st.UndoJobChange(ctx, co, applications.UndoJob{AppID: a, JobID: job2, FromJobID: job1, ActorID: owner, MovedAt: now, Now: now}))
	if n := held(a); n != 1 {
		t.Errorf("held after undo: %d", n)
	}
	// A new job that declares nothing keeps nothing.
	b := newApp("bea@x.test")
	must(st.ChangeJob(ctx, co, applications.JobChange{AppID: b, FromJobID: job1, ToJobID: job2, ActorID: owner, Now: now}))
	if n := held(b); n != 0 {
		t.Errorf("held in a job that declares nothing: %d", n)
	}

	// Retention erases them with the application.
	c := newApp("cleo@x.test")
	if _, err = admin.Exec(ctx, `UPDATE hiring.applications SET retention_until = $2 WHERE id = $1::uuid`, c, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	must(st.DeleteApplication(ctx, co, retention.Due{ID: c, JobID: job1}, now))
	if n := held(c); n != 0 {
		t.Errorf("held after retention: %d", n)
	}
}
