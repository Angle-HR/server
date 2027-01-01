package applications

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Angle-HR/server/internal/hiring/apply"
	"github.com/Angle-HR/server/internal/sensitive"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

type fakeSpecial struct {
	rows   []SealedAnswer
	reads  []SpecialRead
	totals []SpecialTotals
}

func (f *fakeSpecial) pick(categories []string) []SealedAnswer {
	var out []SealedAnswer
	for _, r := range f.rows {
		for _, c := range categories {
			if r.Category == c {
				out = append(out, r)
			}
		}
	}
	return out
}
func (f *fakeSpecial) SpecialAnswers(_ context.Context, _ string, in SpecialRead) ([]SealedAnswer, error) {
	f.reads = append(f.reads, in)
	return f.pick(in.Categories), nil
}
func (f *fakeSpecial) JobSpecialAnswers(_ context.Context, _ string, in SpecialTotals) ([]SealedAnswer, error) {
	f.totals = append(f.totals, in)
	return f.pick(in.Categories), nil
}

func testRing(t *testing.T) *sensitive.Keyring {
	t.Helper()
	k := sensitive.NewKeyring()
	if err := k.Add("uk", "v1:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	return k
}

func specialSvc(t *testing.T) (*Service, *fakeSpecial, func(appID, question, category, answer string)) {
	t.Helper()
	ring, st := testRing(t), &fakeSpecial{}
	jobs := twoJobs{jobs: map[string]*JobAccess{job: {JobID: job, CreatedBy: owner}}, questions: []formschema.FormQuestion{
		{ID: "qh", Type: "long_text", Label: "Health?", SpecialCategory: "health_disability"},
		{ID: "qa", Type: "long_text", Label: "Adjustments?", SpecialCategory: "health_disability", Config: json.RawMessage(`{"adjustments":true}`)},
		{ID: "qc", Type: "single_choice", Label: "Convictions?", Config: json.RawMessage(`{"options":[{"id":"y","label":"Yes"},{"id":"n","label":"No"}]}`)},
		{ID: "qr", Type: "single_choice", Label: "Ethnic group?", Config: json.RawMessage(`{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"},{"id":"c","label":"C"}]}`)},
		{ID: "qw", Type: "long_text", Label: "Your beliefs?"},
	}}
	add := func(appID, question, category, answer string) {
		t.Helper()
		box, err := ring.Seal("uk", []byte(answer), apply.SealAAD(tenant, appID, question))
		if err != nil {
			t.Fatal(err)
		}
		st.rows = append(st.rows, SealedAnswer{AppID: appID, FormID: "f", FormVersion: 1, QuestionID: question, Category: category,
			LegalCondition: "explicit_consent", Purpose: "why", Sealed: box})
	}
	return &Service{Jobs: jobs, Special: st, Opener: ring}, st, add
}

// roleCaller holds exactly what the roles give, unlike caller.
func roleCaller(roles ...rbac.Role) Caller {
	var perms []rbac.Permission
	for _, r := range roles {
		perms = append(perms, rbac.DefaultMatrix[r]...)
	}
	return Caller{UserID: other, OrgID: tenant, Region: "uk", Perms: rbac.NewSet(perms...)}
}

const why = "candidate_request"

// outcome names how a read ended: "ok", "forbidden" or "hidden" (not found).
func outcome(t *testing.T, err error) string {
	t.Helper()
	switch {
	case err == nil:
		return "ok"
	case isCode(err, apperror.CodeForbidden):
		return "forbidden"
	case errors.Is(err, ErrNotFound):
		return "hidden"
	}
	t.Fatalf("unexpected: %v", err)
	return ""
}

// The sensitive data table of Roles and permissions v2: every role, on a job they are assigned to and on another one.
func TestWhoReadsSensitiveAnswers(t *testing.T) {
	ctx := context.Background()
	type want struct{ needs, needsOwn, named, totals string }
	for role, w := range map[rbac.Role]want{
		rbac.RoleFounder:     {"forbidden", "ok", "forbidden", "ok"},
		rbac.RoleHR1:         {"ok", "ok", "forbidden", "forbidden"},
		rbac.RoleHR2:         {"forbidden", "ok", "forbidden", "forbidden"},
		rbac.RoleCoReviewer:  {"hidden", "ok", "hidden", "hidden"},
		rbac.RoleLineManager: {"hidden", "ok", "hidden", "hidden"},
		rbac.RolePayroll:     {"hidden", "hidden", "hidden", "hidden"},
		rbac.RoleEmployee:    {"hidden", "hidden", "hidden", "hidden"},
		rbac.RoleLegal:       {"ok", "ok", "ok", "ok"},
		rbac.RoleDPO:         {"forbidden", "forbidden", "ok", "ok"},
	} {
		svc, _, add := specialSvc(t)
		add(app, "qa", "health_disability", `"step-free access"`)
		c := roleCaller(role)
		_, needs := svc.Adjustments(ctx, c, job, app)
		_, named := svc.SpecialAnswers(ctx, c, job, app, why)
		_, totals := svc.SpecialSummary(ctx, c, job)
		svc.Jobs.(twoJobs).jobs[job].MemberRole = "interviewer"
		_, own := svc.Adjustments(ctx, c, job, app)
		if got := (want{outcome(t, needs), outcome(t, own), outcome(t, named), outcome(t, totals)}); got != w {
			t.Errorf("%s: got %+v, want %+v", role, got, w)
		}
	}
}

func TestAdjustmentsLeaveOutOtherHealthAnswers(t *testing.T) {
	ctx, hr := context.Background(), roleCaller(rbac.RoleHR1)
	svc, st, add := specialSvc(t)
	add(app, "qh", "health_disability", `"a condition"`)
	add(app, "gone", "health_disability", `"from a question the form no longer shows"`)
	if got, err := svc.Adjustments(ctx, hr, job, app); err != nil || got.Needs != "" {
		t.Errorf("not asked: %+v %v", got, err)
	}
	add(app, "qa", "health_disability", `"step-free access"`)
	if got, err := svc.Adjustments(ctx, hr, job, app); err != nil || got.Needs != "step-free access" {
		t.Errorf("needs: %+v %v", got, err)
	}
	want := SpecialRead{JobID: job, AppID: app, ActorID: other, Categories: []string{"health_disability"}, Adjustments: true}
	if len(st.reads) != 2 || !reflect.DeepEqual(st.reads[1], want) {
		t.Errorf("read: %+v", st.reads)
	}
}

// A DPO sees jobs and not their candidates, and a Co-reviewer never decides, whatever they are on the job.
func TestNewRolesStayOutOfCandidates(t *testing.T) {
	a := &JobAccess{CreatedBy: owner, MemberRole: "recruiter"}
	if c := roleCaller(rbac.RoleDPO); canSee(c, a) || canDecide(c, a) || seesCandidates(c) || !canSeeJob(c, a) {
		t.Error("DPO")
	}
	if c := roleCaller(rbac.RoleCoReviewer); !canSee(c, a) || canDecide(c, a) || canSee(c, &JobAccess{CreatedBy: owner}) {
		t.Error("Co-reviewer")
	}
	for _, r := range []rbac.Role{rbac.RoleFounder, rbac.RoleHR1, rbac.RoleHR2, rbac.RoleLineManager, rbac.RoleLegal} {
		if c := roleCaller(r); !canSee(c, a) || !canDecide(c, a) {
			t.Errorf("%s lost what it had", r)
		}
	}
}

func TestSpecialAnswersAreACase(t *testing.T) {
	ctx := context.Background()
	svc, st, add := specialSvc(t)
	add(app, "qh", "health_disability", `"a condition"`)
	add(app, "qc", "criminal_records", `"n"`)
	add(app, "qr", "race_ethnicity", `"a"`)
	add(app, "qw", "religion_belief", `"private"`)
	// A reason from the list is needed, by a Founder who is also Legal too.
	both := roleCaller(rbac.RoleFounder, rbac.RoleLegal)
	for _, reason := range []string{"", "Ada has a bad back", "other"} {
		if _, err := svc.SpecialAnswers(ctx, both, job, app, reason); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("reason %q: %v", reason, err)
		}
	}
	if len(st.reads) != 0 {
		t.Fatalf("a refused read reached the store: %+v", st.reads)
	}
	got, err := svc.SpecialAnswers(ctx, both, job, app, why)
	if err != nil {
		t.Fatal(err)
	}
	want := []SpecialRead{{JobID: job, AppID: app, ActorID: other, Categories: []string{"criminal_records", "health_disability"}, Reason: why}}
	if !reflect.DeepEqual(st.reads, want) {
		t.Errorf("read: %+v", st.reads)
	}
	if len(got.Answers) != 2 || string(got.Answers[0].Answer) != `"a condition"` || got.Answers[0].Label != "Health?" ||
		got.Answers[0].Choices != nil || !reflect.DeepEqual(got.Answers[1].Choices, []string{"No"}) || got.Answers[1].Purpose != "why" {
		t.Errorf("answers: %+v", got.Answers)
	}
}

func TestSpecialAnswersFailClosed(t *testing.T) {
	ctx, legal := context.Background(), roleCaller(rbac.RoleLegal)
	svc, st, add := specialSvc(t)
	add(app, "qh", "health_disability", `"secret words"`)
	// Sealed for one application, filed under another.
	st.rows[0].AppID = job2
	if _, err := svc.SpecialAnswers(ctx, legal, job, app, why); !errors.Is(err, sensitive.ErrCannotOpen) || strings.Contains(err.Error(), "secret") {
		t.Errorf("moved ciphertext: %v", err)
	}
	st.reads = nil
	elsewhere := legal
	elsewhere.Region = "eu"
	if _, err := svc.SpecialAnswers(ctx, elsewhere, job, app, why); !errors.Is(err, ErrNoSpecial) || len(st.reads) != 0 {
		t.Errorf("region without a key: %v %v", err, st.reads)
	}
	if _, err := svc.SpecialSummary(ctx, elsewhere, job); !errors.Is(err, ErrNoSpecial) || len(st.totals) != 0 {
		t.Errorf("summary without a key: %v", err)
	}
	if _, err := (&Service{Jobs: svc.Jobs}).SpecialAnswers(ctx, legal, job, app, why); !errors.Is(err, ErrNoSpecial) {
		t.Errorf("not configured: %v", err)
	}
}

func TestSpecialSummaryHidesSmallGroups(t *testing.T) {
	ctx := context.Background()
	svc, st, add := specialSvc(t)
	n := 0
	answer := func(times int, option string) {
		for i := 0; i < times; i++ {
			n++
			add(fmt.Sprintf("app-%d", n), "qr", "race_ethnicity", `"`+option+`"`)
		}
	}
	answer(12, "a")
	answer(30, "b")
	answer(9, "c")
	add("app-x", "qw", "religion_belief", `"written words"`)
	add("app-x", "qh", "health_disability", `"step-free"`)

	for _, r := range []rbac.Role{rbac.RoleHR1, rbac.RoleHR2} {
		if _, err := svc.SpecialSummary(ctx, roleCaller(r), job); !isCode(err, apperror.CodeForbidden) {
			t.Errorf("%s: %v", r, err)
		}
	}
	if len(st.totals) != 0 {
		t.Fatal("a refused summary reached the store")
	}
	for _, r := range []rbac.Role{rbac.RoleFounder, rbac.RoleLegal, rbac.RoleDPO} {
		got, err := svc.SpecialSummary(ctx, roleCaller(r), job)
		if err != nil {
			t.Fatalf("%s: %v", r, err)
		}
		raw, _ := json.Marshal(got)
		// c is under ten; a goes with it, or c could be worked out.
		want := `{"min_group":10,"questions":[{"question_id":"qr","label":"Ethnic group?","category":"race_ethnicity","groups":[` +
			`{"option_id":"a","label":"A","hidden":true},{"option_id":"b","label":"B","count":30,"hidden":false},{"option_id":"c","label":"C","hidden":true}]}]}`
		if string(raw) != want {
			t.Errorf("%s:\n got %s\nwant %s", r, raw, want)
		}
	}
	answer(1, "c")
	got, err := svc.SpecialSummary(ctx, roleCaller(rbac.RoleLegal), job)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{12, 30, 10} {
		if g := got.Questions[0].Groups[i]; g.Hidden || g.Count == nil || *g.Count != want {
			t.Errorf("group %d: %+v, want %d", i, g, want)
		}
	}
}

func TestChangeJobSaysWhatTheNewJobDeclares(t *testing.T) {
	svc, fc, _ := candidateSvc("")
	jobs := svc.Jobs.(twoJobs)
	jobs.declared = map[string][]formschema.Declaration{
		job:  {{Category: "health_disability"}},
		job2: {{Category: "criminal_records"}},
	}
	svc.Jobs = jobs
	if err := svc.ChangeJob(context.Background(), caller(owner, rbac.JobViewAssigned), job, app, job2); err != nil {
		t.Fatal(err)
	}
	if got := fc.moves[0].DeclaredCategories; !reflect.DeepEqual(got, []string{"criminal_records"}) {
		t.Errorf("declared: %v", got)
	}
}
