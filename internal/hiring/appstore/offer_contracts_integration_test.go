package appstore_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Angle-HR/server/internal/hiring/apphttp"
	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/appstore"
	"github.com/Angle-HR/server/internal/hiring/outbox"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/pkg/rbac"
)

type contractJobs struct {
	appjobs.RegionalJobs
	owner string
}

func (j contractJobs) JobAccess(_ context.Context, _, jobID, _ string) (*appjobs.JobAccess, error) {
	return &appjobs.JobAccess{JobID: jobID, CreatedBy: j.owner, RetentionMonths: 6}, nil
}
func (j contractJobs) JobSummary(context.Context, string, string) (*appjobs.JobSummary, error) {
	return &appjobs.JobSummary{Code: "JB-1", Title: "Engineer", Company: "Acme", PublicID: "abc", RetentionMonths: 6}, nil
}

// contractPeople puts every user in one company, except nobody.
type contractPeople struct{ org, nobody string }

func (p contractPeople) ResolveCaller(_ context.Context, userID string, reg region.Region) (applications.Caller, error) {
	if userID == p.nobody {
		return applications.Caller{}, apphttp.ErrNoOrganization
	}
	return applications.Caller{UserID: userID, OrgID: p.org, Region: string(reg), Perms: rbac.NewSet(rbac.ApplicationView, rbac.ApplicationStageChange, rbac.JobViewAll, rbac.JobManageAny)}, nil
}

// The requests of the web app's contract page (lib/requests.ts), through the API to a real database and, for what was
// sent, to the candidate's page and signature. Set TEST_REGIONAL_ADMIN_DB and TEST_REGIONAL_DB as for the pipeline test.
func TestOfferContractRequests(t *testing.T) {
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
	admin, db := open(adminURL), open(appURL)
	one := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := admin.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	const newUser = `INSERT INTO accounts.users (email, password_hash) VALUES ($1, 'x') RETURNING id::text`
	me, mate := one(newUser, "ctr-1@example.test"), one(newUser, "ctr-2@example.test")
	org := one(`INSERT INTO accounts.organizations (owner_user_id, legal_name, company_role_id) VALUES ($1::uuid, 'CTR Ltd', gen_random_uuid()) RETURNING id::text`, me)
	t.Cleanup(func() {
		for _, q := range []string{"app_offer_events", "app_offers", "app_offer_templates", "app_offer_links", "app_events", "app_messages", "applications", "app_job_stages", "job_applicant_counts", "job_postings"} {
			_, _ = admin.Exec(ctx, `DELETE FROM hiring.`+q+` WHERE tenant_id = $1::uuid`, org)
		}
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.organizations WHERE id = $1::uuid`, org)
		_, _ = admin.Exec(ctx, `DELETE FROM accounts.users WHERE id IN ($1::uuid, $2::uuid)`, me, mate)
	})
	job := one(`INSERT INTO hiring.job_postings (tenant_id, created_by, job_number, public_id, status, title)
		VALUES ($1::uuid, $2::uuid, 1, 'ctr-1', 'published', 'Engineer') RETURNING id::text`, org, me)
	app := one(`INSERT INTO hiring.applications (tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country,
		candidate_market, status, notice_version, notice_acknowledged_at, retention_until, lawful_basis, collection_purpose)
		VALUES ($1::uuid, $2::uuid, gen_random_uuid(), 1, 'Ada Lovelace', 'ada@x.test', 'GB', 'UK', 'in_review', 'v1', now(), now() + interval '1 year', 'consent', 'hiring')
		RETURNING id::text`, org, job)

	st := &appstore.Store{DB: db, Region: "uk"}
	svc := &applications.Service{Store: st, Pipeline: st, Mail: st, Contracts: st, Jobs: contractJobs{owner: me}}
	nobody := newUUID(t, admin)
	as := me
	h := apphttp.New(apphttp.Deps{Callers: contractPeople{org: org, nobody: nobody},
		Identify:     func(context.Context) (string, region.Region, bool) { return as, region.Region("uk"), true },
		Applications: func(region.Region) (*applications.Service, error) { return svc, nil }})
	r := chi.NewRouter()
	h.Mount(r)
	type object = map[string]any
	call := func(want int, method, path, body string) object {
		t.Helper()
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		var out struct {
			Data any `json:"data"`
		}
		if rec.Body.Len() > 0 {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		if list, ok := out.Data.([]any); ok {
			return object{"list": list}
		}
		o, _ := out.Data.(object)
		return o
	}
	offers := "/jobs/" + job + "/applications/" + app + "/offers"

	// saveContractTemplate, and who sees it
	tpl := call(201, "POST", "/hiring/offer-templates", `{"name":"Designer Contract","body":"# CONTRACT\n\n{{company_name}}, {{company_address}}, {{full_name}}","visibility":"me"}`)
	if tpl["owner_id"] != me || tpl["visibility"] != "me" || tpl["uses"] != 0.0 {
		t.Fatalf("template = %v", tpl)
	}
	as = mate
	if l := call(200, "GET", "/hiring/offer-templates", "")["list"].([]any); len(l) != 0 {
		t.Fatalf("a private template is listed to others: %v", l)
	}
	call(404, "DELETE", "/hiring/offer-templates/"+tpl["id"].(string), "")
	call(201, "POST", "/hiring/offer-templates", `{"name":"designer contract","body":"x","visibility":"everyone"}`)
	call(409, "POST", "/hiring/offer-templates", `{"name":"DESIGNER contract","body":"x"}`)
	as = me

	// createContract, from the offer details dialog
	details := `{"job_title":"Engineer","department":"Design","contract_type":"full_time","start_date":"2027-02-01","end_date":"","pay_type":"annually","amount":"39,000","currency":"GBP"}`
	draft := call(201, "POST", offers, `{"body":"","title":"Engineer","compensation":"GBP 39,000 a year","start_date":"2027-02-01","details":`+details+`}`)
	if draft["document"] != nil || draft["status"] != "draft" {
		t.Fatalf("draft = %v", draft)
	}
	id := draft["id"].(string)

	// updateContract, as the editor saves it
	document := `{"source":"template","template_id":"` + tpl["id"].(string) + `","body":"# CONTRACT\n\nActe, 1 High Street, Ada Lovelace\n\nSIGNATURE:\tFOR THE COMPANY:","file":null,"fields":[` +
		`{"id":"f-sign","party":"candidate","kind":"signature","part":2,"x":78,"y":20,"width":104,"height":26},` +
		`{"id":"f-company-sign","party":"company","kind":"signature","part":2,"x":406.123456789,"y":20.1,"width":104,"height":26}]}`
	save := `{"title":"Engineer contract","body":"# CONTRACT","document":` + document + `}`
	call(200, "PATCH", offers+"/"+id, save)
	call(200, "PATCH", offers+"/"+id, `{"title":"Engineer contract","body":"","document":null}`)
	if got := call(200, "GET", offers, "")["list"].([]any)[0].(object); got["document"] != nil || got["body"] != "" {
		t.Fatalf("after taking the contract off = %v", got)
	}
	saved := call(200, "PATCH", offers+"/"+id, save)
	call(400, "PATCH", offers+"/"+id, `{"document":{"source":"template","colour":"red"}}`)
	call(200, "PATCH", offers+"/"+id, `{"collaborator_ids":["`+mate+`"]}`)
	call(400, "PATCH", offers+"/"+id, `{"collaborator_ids":["`+nobody+`"]}`)
	var sentDoc, gotDoc any
	_ = json.Unmarshal([]byte(document), &sentDoc)
	got := call(200, "GET", offers, "")["list"].([]any)[0].(object)
	a, _ := json.Marshal(sentDoc)
	gotDoc = got["document"]
	b, _ := json.Marshal(gotDoc)
	c, _ := json.Marshal(saved["document"])
	if string(a) != string(b) || string(a) != string(c) || got["collaborator_ids"].([]any)[0] != mate || got["details"].(object)["amount"] != "39,000" {
		t.Fatalf("read back = %v\nwant document %s", got, a)
	}

	// discardContract, then recreate (its Undo): terms follow the details
	call(204, "DELETE", offers+"/"+id, "")
	call(404, "DELETE", offers+"/"+id, "")
	again := call(201, "POST", offers, `{"body":"# CONTRACT","title":"Engineer contract","document":`+document+`,"details":`+details+`}`)
	if again["compensation"] != "GBP 39,000 a year" || again["start_date"] != "2027-02-01" {
		t.Fatalf("recreated = %v", again)
	}
	id = again["id"].(string)

	// sendContract
	sent := call(200, "POST", offers+"/"+id+"/send", `{"email":{"subject":"OFFER LETTER","body":"Dear Ada,\n\nhttps://app.test/offers/`+id+`\n\nAnswer by 8 January 2027."},"expires_in_days":7}`)
	if sent["status"] != "sent" || sent["sent_to"] != "ada@x.test" {
		t.Fatalf("sent = %v", sent)
	}
	call(409, "DELETE", offers+"/"+id, "")
	if uses := one(`SELECT uses::text FROM hiring.app_offer_templates WHERE id = $1::uuid AND last_used_at IS NOT NULL`, tpl["id"]); uses != "1" {
		t.Fatalf("uses = %s", uses)
	}
	call(200, "POST", offers+"/"+id+"/send", `{"expires_in_days":7}`)
	if uses := one(`SELECT uses::text FROM hiring.app_offer_templates WHERE id = $1::uuid`, tpl["id"]); uses != "1" {
		t.Fatalf("a resend counted as a use: %s", uses)
	}

	// what the candidate gets: the real link, which opens the offer and signs it
	var body, token string
	if err := admin.QueryRow(ctx, `SELECT body FROM hiring.app_messages WHERE application_id = $1::uuid AND subject = 'OFFER LETTER'`, app).Scan(&body); err != nil {
		t.Fatal(err)
	}
	token = one(`SELECT secret FROM hiring.app_messages WHERE application_id = $1::uuid AND secret <> '' ORDER BY created_at DESC LIMIT 1`, app)
	args, err := outbox.MessageArgs(outbox.DueMessage{Recipient: "ada@x.test", Body: body, Secret: token}, "https://app.test")
	if err != nil || !strings.Contains(args.MessageBody, "\n\nhttps://app.test/offers/"+token+"\n\n") || strings.Contains(args.MessageBody, id) {
		t.Fatalf("email = %q, %v", args.MessageBody, err)
	}
	if page := call(200, "GET", "/public/offers/"+token, ""); page["can_respond"] != true || !strings.Contains(page["body"].(string), "1 High Street") {
		t.Fatalf("candidate's page = %v", page)
	}
	if page := call(200, "POST", "/public/offers/"+token+"/sign", `{"full_name":"Ada Lovelace","consent":true}`); page["status"] != "signed" {
		t.Fatalf("signed = %v", page)
	}
}
