package appstore_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Angle-HR/server/internal/hiring/apphttp"
	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/appstore"
	"github.com/Angle-HR/server/internal/hiring/offerdoc"
	"github.com/Angle-HR/server/internal/hiring/outbox"
	"github.com/Angle-HR/server/internal/hiring/uploads"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/pkg/platform/blob/memory"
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
	return applications.Caller{UserID: userID, OrgID: p.org, Region: string(reg), Perms: rbac.NewSet(rbac.JobViewAll, rbac.JobManageAny)}, nil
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
		for _, q := range []string{"app_offer_files", "app_message_attachments", "app_offer_events", "app_offers", "app_offer_templates", "app_offer_links", "app_events", "app_messages", "applications", "app_job_stages", "job_applicant_counts", "job_postings"} {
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
	docs := memory.New()
	svc := &applications.Service{Store: st, Pipeline: st, Mail: st, Contracts: st, Attach: st, Jobs: contractJobs{owner: me},
		Docs: docs, Scanner: contractScanner{}, ContractPDF: offerdoc.Contracts{}, DocWriter: offerdoc.Write}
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
	upload := func(want int, path, name string, data []byte) object {
		t.Helper()
		var form bytes.Buffer
		w := multipart.NewWriter(&form)
		f, _ := w.CreateFormFile("file", name)
		_, _ = f.Write(data)
		_ = w.Close()
		req := httptest.NewRequest("POST", path, &form)
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var out struct {
			Data object `json:"data"`
		}
		if rec.Code != want || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("upload %s = %d, want %d: %s", name, rec.Code, want, rec.Body)
		}
		return out.Data
	}
	stored := func(prefix string) (n int) {
		t.Helper()
		for _, k := range docs.Keys() {
			if strings.HasPrefix(k, prefix) {
				n++
			}
		}
		return n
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

	// uploadContractFile: a PDF, and a Word file, which becomes one
	pdf, err := offerdoc.Contracts{}.Write(ctx, &applications.ContractData{Title: "x", Body: "Our own contract"})
	if err != nil {
		t.Fatal(err)
	}
	upload(400, offers+"/"+id+"/file", "contract.pdf", []byte("%PDF-1.7 not really"))
	upload(400, offers+"/"+id+"/file", "contract.exe", pdf)
	upload(400, offers+"/"+id+"/file", "contract.pdf", append([]byte("%PDF- EICAR"), pdf...))
	upload(503, offers+"/"+id+"/file", "contract.docx", wordFile(t, "document"))
	svc.Word = contractWord{append([]byte("%PDF-1.7 EICAR "), pdf...)} // hidden in the Word file, found in its PDF
	upload(400, offers+"/"+id+"/file", "contract.docx", wordFile(t, "document"))
	svc.Word = contractWord{pdf}
	if stored("offers/") != 0 {
		t.Fatalf("refused files were stored: %v", docs.Keys())
	}
	upload(400, offers+"/"+id+"/file", "contract.docx", wordFile(t, "sheet"))
	upload(400, offers+"/"+id+"/file", "contract.docx", pdf)
	upload(201, offers+"/"+id+"/file", "contract.pdf", pdf)
	up := upload(201, offers+"/"+id+"/file", "Our contract.dotx", wordFile(t, "template"))
	if up["filename"] != "Our contract.dotx" || up["content_type"] != "application/pdf" || up["url"] == "" || stored("offers/") != 2 {
		t.Fatalf("uploaded = %v, %v", up, docs.Keys())
	}
	fromFile := func(fid string) string {
		return `{"title":"Our contract","body":"","document":{"source":"upload","template_id":"","body":"","file":{"id":"` + fid + `","filename":"Our contract.dotx","content_type":"application/pdf","size_bytes":1,"url":"https://x.test"},"fields":[` +
			`{"id":"f-sign","party":"candidate","kind":"signature","part":0,"x":78,"y":300,"width":104,"height":26}]}}`
	}
	call(400, "PATCH", offers+"/"+id, fromFile(newUUID(t, admin)))
	file := call(200, "PATCH", offers+"/"+id, fromFile(up["id"].(string)))["document"].(object)["file"].(object)
	if file["url"] == "https://x.test" || file["url"] == "" || file["size_bytes"] == 1.0 {
		t.Fatalf("file on the offer = %v", file)
	}
	if kept := one(`SELECT document->'file'->>'url' FROM hiring.app_offers WHERE id = $1::uuid`, id); kept != "" {
		t.Fatalf("a link that expires was saved: %s", kept)
	}
	if link := call(200, "GET", offers+"/"+id+"/document", ""); link["filename"] != "Offer-letter.pdf" || stored("offers/"+org+"/"+id+"/contract.pdf") != 1 {
		t.Fatalf("download = %v", link)
	}

	// discardContract, then recreate (its Undo): terms follow the details
	call(204, "DELETE", offers+"/"+id, "")
	call(404, "DELETE", offers+"/"+id, "")
	if left := one(`SELECT count(*)::text FROM hiring.app_offer_files WHERE tenant_id = $1::uuid`, org); left != "0" || len(docs.Keys()) != 0 {
		t.Fatalf("files left of a draft that is gone: %s, %v", left, docs.Keys())
	}
	again := call(201, "POST", offers, `{"body":"# CONTRACT","title":"Engineer contract","document":`+document+`,"details":`+details+`}`)
	if again["compensation"] != "GBP 39,000 a year" || again["start_date"] != "2027-02-01" {
		t.Fatalf("recreated = %v", again)
	}
	id = again["id"].(string)

	// sendContract
	// an offer edited while it is being sent does not go out: the hash would be of other terms
	old, err := st.Offer(ctx, org, job, app, id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	old.Sequence--
	exp := time.Now().Add(time.Hour)
	old.ExpiresAt = &exp
	if err = st.SendOffer(ctx, org, me, old, "stale", &applications.NewMessage{JobID: job, AppID: app}, time.Now()); !errors.Is(err, applications.ErrStale) {
		t.Fatalf("a stale send = %v", err)
	}
	sent := call(200, "POST", offers+"/"+id+"/send", `{"email":{"subject":"OFFER LETTER","body":"Dear Ada,\n\nhttps://app.test/offers/`+id+`\n\nAnswer by 8 January 2027."},"expires_in_days":7}`)
	if sent["status"] != "sent" || sent["sent_to"] != "ada@x.test" {
		t.Fatalf("sent = %v", sent)
	}
	call(409, "DELETE", offers+"/"+id, "")
	upload(409, offers+"/"+id+"/file", "contract.pdf", pdf)
	if a := one(`SELECT a.filename || ' ' || a.content_type FROM hiring.app_message_attachments a JOIN hiring.app_messages m ON m.id = a.message_id
		WHERE a.application_id = $1::uuid AND m.subject = 'OFFER LETTER'`, app); a != "Offer-letter.pdf application/pdf" || stored("m/"+org) != 1 {
		t.Fatalf("attached = %s, %v", a, docs.Keys())
	}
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
	if page := call(200, "GET", "/public/offers/"+token, ""); page["can_respond"] != true || !strings.Contains(page["body"].(string), "1 High Street") ||
		page["party"] != "candidate" || page["signer_name"] != page["candidate_name"] || len(page["document"].(object)["fields"].([]any)) != 2 {
		t.Fatalf("candidate's page = %v", page)
	}
	if link := call(200, "GET", "/public/offers/"+token+"/document", ""); link["filename"] != "Offer-letter.pdf" {
		t.Fatalf("the contract to read = %v", link)
	}
	// signOffer: every field of theirs, and only those
	sign := "/public/offers/" + token + "/sign"
	const drawn = "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%20viewBox%3D%220%200%2090%2040%22%3E%3Cpath%20d%3D%22M4%204Q20%2036%2040%2020L80%2010h0%22%20fill%3D%22none%22%2F%3E%3C%2Fsvg%3E"
	call(400, "POST", sign, `{"full_name":"Ada Lovelace","consent":true}`)
	call(400, "POST", sign, `{"full_name":"Ada Lovelace","consent":true,"values":{"f-sign":"data:text/html,x"}}`)
	call(400, "POST", sign, `{"full_name":"Ada Lovelace","consent":true,"values":{"f-sign":"`+drawn+`","f-company-sign":"`+drawn+`"}}`)
	call(400, "POST", sign, `{"full_name":"Ada Lovelace","consent":true,"values":{"f-sign":"data:image/png;base64,RUlDQVI="}}`) // EICAR
	page := call(200, "POST", sign, `{"full_name":"Ada Lovelace","consent":true,"values":{"f-sign":"`+drawn+`"}}`)
	if page["status"] != "signed" || page["signed_on"].(object)["candidate"] == nil || page["values"].(object)["f-sign"] == nil {
		t.Fatalf("signed = %v", page)
	}
	call(409, "POST", sign, `{"full_name":"Ada Lovelace","consent":true,"values":{"f-sign":"`+drawn+`"}}`)
	call(409, "POST", "/public/offers/"+token+"/decline", `{"reason":"Other"}`)
	if page = call(200, "GET", "/public/offers/"+token, ""); page["can_respond"] != false || page["status"] != "signed" {
		t.Fatalf("the page after signing = %v", page)
	}
	if link := call(200, "GET", "/public/offers/"+token+"/document", ""); link["filename"] != "offer-signed.pdf" {
		t.Fatalf("the candidate's copy = %v", link)
	}
	if o := call(200, "GET", offers, "")["list"].([]any)[0].(object); !strings.HasPrefix(o["candidate_values"].(object)["f-sign"].(string), "data:image/svg+xml") {
		t.Fatalf("what the company sees = %v", o)
	}
	if h := one(`SELECT data->>'answers_hash' FROM hiring.app_offer_events WHERE offer_id = $1::uuid AND type = 'signed'`, id); len(h) != 64 {
		t.Fatalf("evidence of the fields = %q", h)
	}
	if link := call(200, "GET", offers+"/"+id+"/document", ""); link["filename"] != "offer-signed.pdf" {
		t.Fatalf("the signed contract = %v", link)
	}

	// retention finds every object the application left
	due, err := st.DueApplications(ctx, org, time.Now().AddDate(3, 0, 0), 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %v, %v", due, err)
	}
	for _, k := range docs.Keys() {
		if !slices.Contains(due[0].Keys, k) {
			t.Errorf("%s is left behind", k)
		}
	}

	// a contract from a file: sent, read and signed with a picture; its pages come back with the signature after them
	second := one(`INSERT INTO hiring.applications (tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country,
		candidate_market, status, notice_version, notice_acknowledged_at, retention_until, lawful_basis, collection_purpose)
		VALUES ($1::uuid, $2::uuid, gen_random_uuid(), 1, 'Grace Hopper', 'grace@x.test', 'GB', 'UK', 'in_review', 'v1', now(), now() + interval '1 year', 'consent', 'hiring')
		RETURNING id::text`, org, job)
	offers = "/jobs/" + job + "/applications/" + second + "/offers"
	id = call(201, "POST", offers, `{"title":"Our contract"}`)["id"].(string)
	up = upload(201, offers+"/"+id+"/file", "Our contract.docx", wordFile(t, "document"))
	call(200, "PATCH", offers+"/"+id, fromFile(up["id"].(string)))
	call(200, "POST", offers+"/"+id+"/send", `{"expires_in_days":7}`)
	token = one(`SELECT secret FROM hiring.app_messages WHERE application_id = $1::uuid AND secret <> '' ORDER BY created_at DESC LIMIT 1`, second)
	doc := call(200, "GET", "/public/offers/"+token, "")["document"].(object)
	if doc["source"] != "upload" || doc["file"].(object)["url"] == "" {
		t.Fatalf("the file to read = %v", doc)
	}
	var pic bytes.Buffer
	if err = png.Encode(&pic, image.NewNRGBA(image.Rect(0, 0, 60, 30))); err != nil {
		t.Fatal(err)
	}
	photo := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pic.Bytes())
	call(200, "POST", "/public/offers/"+token+"/sign", `{"full_name":"Grace Hopper","consent":true,"values":{"f-sign":"`+photo+`"}}`)
	r1, err := docs.Open(ctx, one(`SELECT pdf_key FROM hiring.app_offers WHERE id = $1::uuid`, id))
	if err != nil {
		t.Fatal(err)
	}
	signed, _ := io.ReadAll(r1)
	_ = r1.Close()
	before, _ := offerdoc.Contracts{}.Pages(ctx, pdf)
	if after, err := (offerdoc.Contracts{}).Pages(ctx, signed); err != nil || after != before+2 {
		t.Fatalf("the signed file has %d pages, the contract %d: %v", after, before, err)
	}

	// declineOffer, with a message
	third := one(`INSERT INTO hiring.applications (tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country,
		candidate_market, status, notice_version, notice_acknowledged_at, retention_until, lawful_basis, collection_purpose)
		VALUES ($1::uuid, $2::uuid, gen_random_uuid(), 1, 'Joan Clarke', 'joan@x.test', 'GB', 'UK', 'in_review', 'v1', now(), now() + interval '1 year', 'consent', 'hiring')
		RETURNING id::text`, org, job)
	offers = "/jobs/" + job + "/applications/" + third + "/offers"
	id = call(201, "POST", offers, `{"body":"Welcome","title":"Letter"}`)["id"].(string)
	call(200, "POST", offers+"/"+id+"/send", `{"expires_in_days":7}`)
	token = one(`SELECT secret FROM hiring.app_messages WHERE application_id = $1::uuid AND secret <> '' ORDER BY created_at DESC LIMIT 1`, third)
	if words := call(200, "GET", "/public/offers/"+token, ""); words["document"] != nil {
		t.Fatalf("an offer of words alone = %v", words)
	}
	call(400, "POST", "/public/offers/"+token+"/decline", `{"reason":"Other","message":"`+strings.Repeat("a", 1001)+`"}`)
	call(204, "POST", "/public/offers/"+token+"/decline", `{"reason":"Accepted another offer","message":"Thank you.\n\nJoan"}`)
	if o := call(200, "GET", offers, "")["list"].([]any)[0].(object); o["decline_reason"] != "Accepted another offer" || o["decline_message"] != "Thank you.\n\nJoan" {
		t.Fatalf("declined = %v", o)
	}
}

// contractScanner finds malware in anything that says EICAR.
type contractScanner struct{}

func (contractScanner) Scan(_ context.Context, r io.Reader) (uploads.Verdict, error) {
	b, err := io.ReadAll(r)
	return uploads.Verdict{Clean: !bytes.Contains(b, []byte("EICAR"))}, err
}

type contractWord struct{ pdf []byte }

func (w contractWord) ToPDF(context.Context, string, []byte) ([]byte, error) { return w.pdf, nil }

// wordFile is the least of an Office file whose main part is a Word document, a Word template or something else.
func wordFile(t *testing.T, main string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, err := z.Create("[Content_Types].xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(f, `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.`+main+`.main+xml"/></Types>`)
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
