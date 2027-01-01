package applicationsvc_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/appstore"
	"github.com/Angle-HR/server/internal/hiring/jobsource"
	"github.com/Angle-HR/server/pkg/rbac"
)

// The candidates list against a real database, from the service down: who is in which tab, which application a row
// shows, and what a person with limited access gets. It runs when TEST_REGIONAL_ADMIN_DB and TEST_REGIONAL_DB are
// set (see TestPipelineIntegration in internal/hiring/appstore).
func TestCandidatesIntegration(t *testing.T) {
	adminURL, appURL := os.Getenv("TEST_REGIONAL_ADMIN_DB"), os.Getenv("TEST_REGIONAL_DB")
	if adminURL == "" || appURL == "" {
		t.Skip("TEST_REGIONAL_ADMIN_DB and TEST_REGIONAL_DB are not set")
	}
	ctx := context.Background()
	open := func(url string) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	admin, app := open(adminURL), open(appURL)
	id := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := admin.QueryRow(ctx, sql+` RETURNING id::text`, args...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	var users, companies []string
	t.Cleanup(func() {
		for _, co := range companies {
			for _, tbl := range []string{"app_tags", "applications", "app_job_stages", "job_applicant_counts", "job_members", "job_postings"} {
				_, _ = admin.Exec(ctx, `DELETE FROM hiring.`+tbl+` WHERE tenant_id = $1::uuid`, co)
			}
			_, _ = admin.Exec(ctx, `DELETE FROM accounts.organizations WHERE id = $1::uuid`, co)
		}
		for _, u := range users {
			_, _ = admin.Exec(ctx, `DELETE FROM accounts.users WHERE id = $1::uuid`, u)
		}
	})
	user := func(email string) string {
		u := id(`INSERT INTO accounts.users (email, password_hash) VALUES ($1, 'x')`, email)
		users = append(users, u)
		return u
	}
	company := func(owner string) string {
		co := id(`INSERT INTO accounts.organizations (owner_user_id, legal_name, company_role_id) VALUES ($1::uuid, 'CIT Ltd', gen_random_uuid())`, owner)
		companies = append(companies, co)
		return co
	}
	founder, recruiter, stranger := user("cit-1@example.test"), user("cit-2@example.test"), user("cit-3@example.test")
	co, co2 := company(founder), company(stranger)
	number := 0
	newJob := func(tenant, by, title string) string {
		number++
		return id(`INSERT INTO hiring.job_postings (tenant_id, created_by, job_number, public_id, status, title)
			VALUES ($1::uuid, $2::uuid, $3::int, 'cit-' || $3::int, 'published', $4)`, tenant, by, number, title)
	}
	designer, researcher, cfo := newJob(co, founder, "Product Designer"), newJob(co, founder, "UX Researcher"), newJob(co, founder, "CFO")
	foreign := newJob(co2, stranger, "Foreign")
	if _, err := admin.Exec(ctx, `INSERT INTO hiring.job_members (job_id, user_id, role, tenant_id, retention_until, lawful_basis, collection_purpose)
		VALUES ($1, $3, 'recruiter', $4, now(), 'contract', 'hiring'), ($2, $3, 'interviewer', $4, now(), 'contract', 'hiring')`,
		designer, researcher, recruiter, co); err != nil {
		t.Fatal(err)
	}
	stage := func(job, kind, name string, pos int) string {
		return id(`INSERT INTO hiring.app_job_stages (tenant_id, job_id, key, name, kind, position) VALUES ($1::uuid, $2::uuid, $3::text, $3::text, $4, $5)`, co, job, name, kind, pos)
	}
	dInterview, dPhone := stage(designer, "interview", "Interview", 3), stage(designer, "custom", "Phone screen", 2)
	rShort := stage(researcher, "shortlisted", "Shortlisted", 2)
	now := time.Now().UTC().Truncate(time.Microsecond)
	apply := func(tenant, job, name, email, status, stageID, source string, daysAgo int) string {
		return id(`INSERT INTO hiring.applications
			(tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country, candidate_market, status, stage_id, source,
			 submitted_at, notice_version, notice_acknowledged_at, retention_until, lawful_basis, collection_purpose, decided_at)
			VALUES ($1::uuid, $2::uuid, gen_random_uuid(), 1, $3, $4, 'GB', 'UK', $5, NULLIF($6, '')::uuid, $7, $8, 'v1', now(), now() + interval '1 year', 'consent', 'hiring',
			 CASE WHEN $5 IN ('hired', 'rejected', 'withdrawn') THEN now() END)`,
			tenant, job, name, email, status, stageID, source, now.Add(-time.Duration(daysAgo)*24*time.Hour))
	}
	// Priya: two open applications, the newest for UX Researcher.
	priyaD := apply(co, designer, "Priya Shah", "priya@x.test", "in_review", dInterview, "linkedin", 5)
	priyaR := apply(co, researcher, "Priya Shah", "Priya@X.test", "received", rShort, "careers", 1)
	// She moved between the two, so each has its own country.
	if _, err := admin.Exec(ctx, `UPDATE hiring.applications SET candidate_country = 'FR', candidate_market = 'EU' WHERE id = $1::uuid`, priyaR); err != nil {
		t.Fatal(err)
	}
	// Sam: open for one job, disqualified (and newer) for another.
	samD := apply(co, designer, "Sam Okoro", "sam@x.test", "flagged", "", "direct", 20)
	samR := apply(co, researcher, "Sam Okoro", "sam@x.test", "rejected", "", "careers", 2)
	// Hana: hired once, turned down later for another job.
	hanaD := apply(co, designer, "Hana Ito", "hana@x.test", "hired", "", "linkedin", 40)
	apply(co, researcher, "Hana Ito", "hana@x.test", "rejected", "", "direct", 3)
	// Will withdrew; Dee was turned down for two jobs, the CFO one being the newest.
	willD := apply(co, designer, "will_100% real", "will@x.test", "withdrawn", "", "direct", 4)
	deeD := apply(co, designer, "Dee Lund", "dee@x.test", "rejected", "", "direct", 9)
	deeC := apply(co, cfo, "Dee Lund", "dee@x.test", "rejected", "", "headhunter", 6)
	// Cleo applied only for the job the recruiter cannot see, Amy is in a custom stage.
	cleo := apply(co, cfo, "Cleo Mann", "cleo@x.test", "received", "", "headhunter", 0)
	amy := apply(co, designer, "amy Bell", "amy@x.test", "in_review", dPhone, "direct", 7)
	// Another company's candidate with the same address.
	apply(co2, foreign, "Priya Shah", "priya@x.test", "hired", "", "direct", 0)

	svc := &applications.Service{People: &appstore.Store{DB: app, Region: "uk"}, Jobs: jobsource.NewRegional(app)}
	all := applications.Caller{UserID: founder, OrgID: co, Perms: rbac.NewSet(rbac.ApplicationView, rbac.ApplicationStageChange, rbac.JobViewAll)}
	some := applications.Caller{UserID: recruiter, OrgID: co, Perms: rbac.NewSet(rbac.ApplicationView, rbac.ApplicationStageChange, rbac.JobViewAssigned)}
	get := func(c applications.Caller, q applications.CandidateQuery) *applications.CandidatePage {
		t.Helper()
		p, err := svc.ListCandidates(ctx, c, q)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	apps := func(p *applications.CandidatePage) []string {
		out := []string{}
		for _, i := range p.Items {
			out = append(out, i.ApplicationID)
		}
		return out
	}
	check := func(what string, p *applications.CandidatePage, want ...string) {
		t.Helper()
		if want == nil {
			want = []string{}
		}
		if got := apps(p); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v (%+v)", what, got, want, p.Items)
		}
	}
	type Q = applications.CandidateQuery

	// Tabs: one row per person, each person in one tab, counted once.
	p := get(all, Q{})
	check("active", p, cleo, priyaR, amy, samD)
	if *p.Counts != (applications.CandidateCounts{Active: 4, Interview: 1, Hired: 1, Disqualified: 2, All: 7}) {
		t.Errorf("counts %+v", *p.Counts)
	}
	if r := p.Items[1]; r.JobTitle != "UX Researcher" || r.Stage != "Shortlisted" || r.StageKind != "shortlisted" || r.OtherApplications != 1 || r.Name != "Priya Shah" {
		t.Errorf("Priya's row %+v", r)
	}
	if r := p.Items[3]; r.Stage != "Applied" || r.StageKind != "applied" || r.OtherApplications != 1 {
		t.Errorf("an open application without a stage is in Applied: %+v", r)
	}
	others := func(what string, p *applications.CandidatePage, want ...[]string) {
		t.Helper()
		got := [][]string{}
		for _, i := range p.Items {
			got = append(got, i.OtherJobs)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: other jobs %v, want %v", what, got, want)
		}
	}
	others("active", p, []string{}, []string{"Product Designer"}, []string{}, []string{"UX Researcher"})
	check("hired", get(all, Q{Tab: "hired"}), hanaD)
	// Priya is in Interview for her older application, which is the one shown there.
	check("interview", get(all, Q{Tab: "interview"}), priyaD)
	check("interview, filtered by another job", get(all, Q{Tab: "interview", JobIDs: []string{researcher}}))
	p = get(all, Q{Tab: "disqualified"})
	check("disqualified", p, willD, deeC)
	if p.Items[0].Stage != "Withdrawn" || p.Items[0].StageKind != "withdrawn" || p.Items[1].Stage != "Disqualified" {
		t.Errorf("closed stages %+v", p.Items)
	}
	// All: an open application before a hired one before any other, then the newest.
	check("all", get(all, Q{Tab: "all"}), cleo, priyaR, willD, deeC, amy, samD, hanaD)

	// Filters: all of them on one application, which is the one shown.
	p = get(all, Q{JobIDs: []string{designer}})
	check("by job", p, priyaD, amy, samD)
	if p.Items[0].JobTitle != "Product Designer" || p.Items[0].Stage != "Interview" || !p.Items[0].SubmittedAt.Equal(now.Add(-5*24*time.Hour)) {
		t.Errorf("Priya filtered by Product Designer: %+v", p.Items[0])
	}
	if *p.Counts != (applications.CandidateCounts{Active: 4, Interview: 1, Hired: 1, Disqualified: 2, All: 7}) {
		t.Errorf("filters must not change the counts: %+v", *p.Counts)
	}
	check("job and stage of two applications", get(all, Q{JobIDs: []string{researcher}, Stages: []string{"Interview"}}))
	check("job and source of two applications", get(all, Q{JobIDs: []string{researcher}, Sources: []string{"linkedin"}, Tab: "all"}))
	check("job, stage and source of one", get(all, Q{JobIDs: []string{designer, cfo}, Stages: []string{"INTERVIEW"}, Sources: []string{"linkedin"}}), priyaD)
	check("any of the stages", get(all, Q{Stages: []string{"phone screen", "Shortlisted"}}), priyaR, amy)
	check("every stage in all", get(all, Q{Tab: "all", Stages: []string{"Disqualified"}, JobIDs: []string{researcher}, Sources: []string{"careers"}}), samR)
	check("applied from", get(all, Q{AppliedFrom: now.Add(-36 * time.Hour)}), cleo, priyaR)
	check("disqualified by an older application", get(all, Q{Tab: "disqualified", JobIDs: []string{designer}}), willD, deeD)

	// Search: name or email, any case, with wildcards taken literally.
	check("by name", get(all, Q{Query: "PRIYA s"}), priyaR)
	check("by email", get(all, Q{Query: "sam@x"}), samD)
	check("a percent sign", get(all, Q{Tab: "all", Query: "0% r"}), willD)
	check("an underscore", get(all, Q{Tab: "all", Query: "l_1"}), willD)

	// Nothing here, but something elsewhere, or nothing at all.
	if p = get(all, Q{Query: "hana"}); len(p.Items) != 0 || !p.MatchesInOtherTabs {
		t.Errorf("a hired person searched in active: %+v", p)
	}
	if p = get(all, Q{Query: "nobody"}); len(p.Items) != 0 || p.MatchesInOtherTabs {
		t.Errorf("no match anywhere: %+v", p)
	}
	if p = get(all, Q{Query: "priya"}); p.MatchesInOtherTabs {
		t.Error("matches here say nothing about other tabs")
	}

	// Sorting, also across pages: two at a time gives the same list, without gaps or repeats.
	for order, want := range map[string][]string{
		"newest": {cleo, priyaR, willD, deeC, amy, samD, hanaD},
		"oldest": {hanaD, samD, amy, deeC, willD, priyaR, cleo},
		"name":   {amy, cleo, deeC, hanaD, priyaR, samD, willD},
	} {
		check(order, get(all, Q{Tab: "all", Sort: order}), want...)
		var got []string
		cursor := ""
		for i := 0; i < 10; i++ {
			p = get(all, Q{Tab: "all", Sort: order, Limit: 2, Cursor: cursor})
			got = append(got, apps(p)...)
			if (p.Counts != nil) != (cursor == "") || (p.Options != nil) != (cursor == "") {
				t.Errorf("%s: counts and options come with the first page only", order)
			}
			if cursor = p.NextCursor; cursor == "" {
				break
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s in pages: got %v, want %v", order, got, want)
		}
	}

	// Options: what the visible candidates have, stages in pipeline order.
	o := get(all, Q{}).Options
	var stages, titles []string
	for _, s := range o.Stages {
		stages = append(stages, s.Name)
	}
	for _, j := range o.Jobs {
		titles = append(titles, j.Title)
	}
	if strings.Join(stages, ",") != "Applied,Phone screen,Shortlisted,Interview,Hired,Disqualified,Withdrawn" ||
		strings.Join(titles, ",") != "CFO,Product Designer,UX Researcher" || strings.Join(o.Sources, ",") != "careers,direct,headhunter,linkedin" {
		t.Errorf("options %v %v %v", stages, titles, o.Sources)
	}

	// Limited access: the CFO job and its candidates are nowhere.
	p = get(some, Q{})
	check("recruiter, active", p, priyaR, amy, samD)
	if *p.Counts != (applications.CandidateCounts{Active: 3, Interview: 1, Hired: 1, Disqualified: 2, All: 6}) {
		t.Errorf("recruiter counts %+v", *p.Counts)
	}
	if len(p.Options.Jobs) != 2 || strings.Contains(strings.Join(p.Options.Sources, ","), "headhunter") {
		t.Errorf("recruiter options %+v", p.Options)
	}
	p = get(some, Q{Tab: "disqualified", Query: "dee"})
	check("recruiter, Dee's visible application", p, deeD)
	if p.Items[0].OtherApplications != 0 {
		t.Errorf("a hidden application is counted: %+v", p.Items[0])
	}
	others("a hidden job is not named", p, []string{})
	// A person's other applications: open ones first, only for jobs the caller can see.
	// What a team has done with an application: opened it, tagged it, and who follows it.
	if _, err := admin.Exec(ctx, `UPDATE hiring.applications SET first_opened_at = now(), first_opened_by = $2::uuid WHERE id = ANY($1::uuid[])`,
		[]string{priyaD, amy}, founder); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO hiring.app_follows (application_id, user_id, tenant_id) VALUES ($1, $3, $5), ($2, $4, $5)`,
		amy, samD, founder, recruiter, co); err != nil {
		t.Fatal(err)
	}
	tag := id(`INSERT INTO hiring.app_tags (tenant_id, name) VALUES ($1::uuid, 'Remote')`, co)
	if _, err := admin.Exec(ctx, `INSERT INTO hiring.app_application_tags (application_id, tag_id, tenant_id) VALUES ($1, $2, $3)`, priyaD, tag, co); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	check("opened", get(all, Q{Opened: &yes}), priyaD, amy)
	check("not opened", get(all, Q{Opened: &no}), cleo, priyaR, samD)
	check("the founder follows", get(all, Q{Followed: true}), amy)
	check("the recruiter follows", get(some, Q{Followed: true}), samD)
	check("tagged", get(all, Q{TagIDs: []string{tag}}), priyaD)
	check("picked ones", get(all, Q{Tab: "all", ApplicationIDs: []string{samD, hanaD}}), samD, hanaD)
	check("picked, not visible", get(some, Q{Tab: "all", ApplicationIDs: []string{cleo}}))
	p = get(all, Q{Query: "amy"})
	if i := p.Items[0]; !i.Opened || !i.Followed {
		t.Errorf("amy's row: %+v", i)
	}
	if p = get(some, Q{Query: "amy"}); p.Items[0].Followed {
		t.Error("another person's follow shows as the caller's")
	}
	// The recruiter decides on the designer job and only interviews for the other.
	for job, want := range map[string]bool{designer: true, researcher: false} {
		if p = get(some, Q{Query: "priya", JobIDs: []string{job}}); p.Items[0].CanDecide != want {
			t.Errorf("can decide: %+v, want %v", p.Items, want)
		}
	}

	rest := func(what string, c applications.Caller, job, app string, want ...string) {
		t.Helper()
		got := []string{}
		list, err := svc.OtherApplications(ctx, c, job, app)
		for _, a := range list {
			got = append(got, a.ApplicationID)
		}
		if err != nil || !slices.Equal(got, want) && len(got)+len(want) > 0 {
			t.Errorf("%s: %v, %v; want %v", what, got, err, want)
		}
	}
	rest("priya, any case of her address", all, designer, priyaD, priyaR)
	rest("sam, open before newer", all, researcher, samR, samD)
	rest("dee, for the founder", all, designer, deeD, deeC)
	rest("dee, without the hidden job", some, designer, deeD)
	rest("amy has one", all, designer, amy)
	if _, err := svc.OtherApplications(ctx, all, researcher, priyaD); !errors.Is(err, applications.ErrNotFound) {
		t.Errorf("an application of another job: %v", err)
	}
	// The country is that of the application shown.
	for job, want := range map[string]string{researcher: "FR", designer: "GB"} {
		if p = get(all, Q{Query: "priya", JobIDs: []string{job}}); len(p.Items) != 1 || p.Items[0].Country != want {
			t.Errorf("country: %+v, want %s", p.Items, want)
		}
	}
	others("the founder sees it", get(all, Q{Tab: "disqualified", Query: "dee"}), []string{"Product Designer"})
	for name, q := range map[string]Q{"search": {Query: "cleo"}, "job": {JobIDs: []string{cfo}}, "source": {Sources: []string{"headhunter"}}, "foreign job": {JobIDs: []string{foreign}}} {
		for _, tab := range []string{"active", "all"} {
			q.Tab = tab
			if p = get(some, q); len(p.Items) != 0 || p.MatchesInOtherTabs {
				t.Errorf("recruiter finds hidden candidates by %s in %s: %+v", name, tab, p)
			}
		}
	}
	// Someone on no job, and another company.
	if p = get(applications.Caller{UserID: stranger, OrgID: co, Perms: some.Perms}, Q{Tab: "all"}); len(p.Items) != 0 || p.Counts.All != 0 {
		t.Errorf("on no job: %+v", p)
	}
	p = get(applications.Caller{UserID: stranger, OrgID: co2, Perms: all.Perms}, Q{Tab: "all"})
	if len(p.Items) != 1 || p.Items[0].Stage != "Hired" || p.Items[0].OtherApplications != 0 {
		t.Errorf("the other company: %+v", p.Items)
	}

	// A deleted job takes its candidates out of the list; a cursor to a deleted application is refused.
	first := get(all, Q{Tab: "all", Sort: "name", Limit: 2})
	if _, err := admin.Exec(ctx, `UPDATE hiring.job_postings SET deleted_at = now() WHERE id = $1::uuid`, cfo); err != nil {
		t.Fatal(err)
	}
	if p = get(all, Q{Tab: "all"}); p.Counts.All != 6 {
		t.Errorf("a deleted job's candidate is still counted: %+v", *p.Counts)
	}
	if _, err := admin.Exec(ctx, `DELETE FROM hiring.applications WHERE id = $1::uuid`, cleo); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListCandidates(ctx, all, Q{Tab: "all", Sort: "name", Limit: 2, Cursor: first.NextCursor}); err == nil || errors.Is(err, applications.ErrCandidateCursor) {
		t.Errorf("a cursor to a deleted application: %v", err)
	}
}
