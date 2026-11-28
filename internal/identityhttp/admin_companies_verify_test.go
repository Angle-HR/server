package identityhttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Angle-HR/server/internal/auth"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/pkg/apperror"
)

// handVerifyOrg is an OrgReview that also lists and verifies, as OrgGRPC does.
type handVerifyOrg struct {
	OrgReview
	rows     map[region.Region][]AdminCompanyItem
	listed   []AdminCompanyQuery
	verified []string
	verr     error
}

func (f *handVerifyOrg) ListCompanies(_ context.Context, reg region.Region, q AdminCompanyQuery) ([]AdminCompanyItem, error) {
	f.listed = append(f.listed, q)
	return f.rows[reg], nil
}

func (f *handVerifyOrg) VerifyCompanyManually(_ context.Context, id string, reg region.Region, reviewer, note string) (string, error) {
	if f.verr != nil {
		return "", f.verr
	}
	f.verified = append(f.verified, id+"|"+string(reg)+"|"+reviewer+"|"+note)
	return "verified", nil
}

func companiesRouter(org OrgReview) http.Handler {
	h := &AdminHandler{Org: org}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.WithAdmin(req.Context(), testReviewerID, "ops@example.com", []string{"verification:review"})))
		})
	})
	r.Get("/companies", h.listCompanies)
	r.Post("/companies/{id}/verify", h.verifyCompany)
	return r
}

func send(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestVerifyCompanyManually(t *testing.T) {
	org := &handVerifyOrg{}
	h := companiesRouter(org)
	base := "/companies/" + testKYBOrgID + "/verify"

	for name, c := range map[string]struct {
		target, body string
		want         int
	}{
		"no note":        {base + "?region=uk", `{"note":"  "}`, http.StatusBadRequest},
		"note too long":  {base + "?region=uk", `{"note":"` + strings.Repeat("x", 1001) + `"}`, http.StatusBadRequest},
		"no region":      {base, `{"note":"saw the certificate"}`, http.StatusBadRequest},
		"global region":  {base + "?region=global", `{"note":"saw the certificate"}`, http.StatusBadRequest},
		"bad body":       {base + "?region=uk", `nope`, http.StatusBadRequest},
		"bad company id": {"/companies/nope/verify?region=uk", `{"note":"saw the certificate"}`, http.StatusBadRequest},
	} {
		if rec := send(t, h, http.MethodPost, c.target, c.body); rec.Code != c.want {
			t.Errorf("%s: status %d, want %d (%s)", name, rec.Code, c.want, rec.Body)
		}
	}
	if len(org.verified) != 0 {
		t.Fatalf("a refused request verified: %v", org.verified)
	}

	rec := send(t, h, http.MethodPost, base+"?region=uk", `{"note":"  saw the certificate of incorporation  "}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"verified"`) {
		t.Fatalf("verify: %d %s", rec.Code, rec.Body)
	}
	want := testKYBOrgID + "|uk|" + testReviewerID.String() + "|saw the certificate of incorporation"
	if len(org.verified) != 1 || org.verified[0] != want {
		t.Fatalf("verified = %v, want %q", org.verified, want)
	}

	org.verr = apperror.New(apperror.CodeConflict, "action not available for the current verification status")
	if rec = send(t, h, http.MethodPost, base+"?region=uk", `{"note":"again"}`); rec.Code != http.StatusConflict {
		t.Fatalf("already verified: %d %s", rec.Code, rec.Body)
	}
}

func TestVerifyCompanyNeedsAnOrgThatCan(t *testing.T) {
	// The database-backed OrgReview cannot verify by hand: the route says so instead of crashing.
	h := companiesRouter(&OrgDB{})
	rec := send(t, h, http.MethodPost, "/companies/"+testKYBOrgID+"/verify?region=uk", `{"note":"checked"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503 (%s)", rec.Code, rec.Body)
	}
}

func TestListCompanies(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	org := &handVerifyOrg{rows: map[region.Region][]AdminCompanyItem{
		region.RegionUK: {
			{CompanyID: "uk-new", Region: "uk", LegalName: "Newer Ltd", Kind: "business", VerificationStatus: "not_started", CreatedAt: now},
			{CompanyID: "uk-old", Region: "uk", LegalName: "Older Ltd", Kind: "business", VerificationStatus: "verified", CreatedAt: now.Add(-48 * time.Hour)},
		},
		region.RegionEU: {{CompanyID: "eu-mid", Region: "eu", LegalName: "Anna Meyer", Kind: "individual", VerificationStatus: "pending", CreatedAt: now.Add(-24 * time.Hour)}},
	}}
	h := companiesRouter(org)

	rec := send(t, h, http.MethodGet, "/companies?limit=2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if strings.Index(body, "uk-new") > strings.Index(body, "eu-mid") || strings.Contains(body, "uk-old") {
		t.Fatalf("regions are not merged newest first and cut to the page: %s", body)
	}
	if len(org.listed) != len(region.All()) {
		t.Fatalf("asked %d regions, want %d", len(org.listed), len(region.All()))
	}

	org.listed = nil
	if rec = send(t, h, http.MethodGet, "/companies?region=eu&status=pending&kind=individual&q=meyer", ""); rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body)
	}
	if len(org.listed) != 1 || org.listed[0].Query != "meyer" || org.listed[0].Status != "pending" || org.listed[0].Kind != "individual" {
		t.Fatalf("listed = %+v", org.listed)
	}

	for _, bad := range []string{"?status=done", "?kind=robot", "?region=mars", "?region=global"} {
		if rec = send(t, h, http.MethodGet, "/companies"+bad, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, rec.Code)
		}
	}
}
