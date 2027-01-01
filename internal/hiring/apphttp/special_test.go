package apphttp

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/apply"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/internal/sensitive"
	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

const specialOrg = "11111111-1111-4111-8111-111111111111"

type legalCaller struct{}

func (legalCaller) ResolveCaller(_ context.Context, userID string, _ region.Region) (applications.Caller, error) {
	return applications.Caller{UserID: userID, OrgID: specialOrg, Region: "uk", Perms: rbac.NewSet(rbac.DefaultMatrix[rbac.RoleLegal]...)}, nil
}

func (stubJobs) FrozenQuestions(context.Context, string, string, int) ([]formschema.FormQuestion, error) {
	return []formschema.FormQuestion{{ID: "q1", Type: "long_text", Label: "Adjustments?", SpecialCategory: "health_disability", Config: []byte(`{"adjustments":true}`)}}, nil
}

type stubSpecial struct{ rows []applications.SealedAnswer }

func (s stubSpecial) SpecialAnswers(context.Context, string, applications.SpecialRead) ([]applications.SealedAnswer, error) {
	return s.rows, nil
}
func (stubSpecial) JobSpecialAnswers(context.Context, string, applications.SpecialTotals) ([]applications.SealedAnswer, error) {
	return nil, nil
}

func TestSpecialAnswerRoutes(t *testing.T) {
	ring := sensitive.NewKeyring()
	if err := ring.Add("uk", "v1:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))); err != nil {
		t.Fatal(err)
	}
	box, err := ring.Seal("uk", []byte(`"step-free access"`), apply.SealAAD(specialOrg, tApp, "q1"))
	if err != nil {
		t.Fatal(err)
	}
	special := stubSpecial{rows: []applications.SealedAnswer{{AppID: tApp, QuestionID: "q1", Category: "health_disability", Sealed: box}}}
	with := func(dir CallerResolver, opener applications.Opener) http.Handler {
		h := appHandler(dir, &stubAppStore{})
		h.Applications = func(region.Region) (*applications.Service, error) {
			return &applications.Service{Store: &stubAppStore{}, Jobs: stubJobs{}, Special: special, Opener: opener}, nil
		}
		return appRouter(h)
	}
	open, summary := "/jobs/"+tJob+"/applications/"+tApp+"/special-answers", "/jobs/"+tJob+"/applications/special-answers/summary"
	h := with(legalCaller{}, ring)
	rec := do(h, http.MethodPost, open, `{"reason":"arrange_adjustments"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"answer":"step-free access"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("open: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if rec = do(h, http.MethodGet, summary, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"min_group":10`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("summary: %d %s", rec.Code, rec.Body)
	}
	needs := "/jobs/" + tJob + "/applications/" + tApp + "/adjustments"
	if rec = do(h, http.MethodGet, needs, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":{"needs":"step-free access"}`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("needs: %d %s", rec.Code, rec.Body)
	}
	for name, tc := range map[string]struct {
		h                  http.Handler
		method, path, body string
		code               int
	}{
		"no reason":         {h, http.MethodPost, open, `{}`, 400},
		"an unknown field":  {h, http.MethodPost, open, `{"reason":"legal_duty","categories":["race_ethnicity"]}`, 400},
		"a typed reason":    {h, http.MethodPost, open, `{"reason":"Ada has a bad back"}`, 400},
		"no permission (3)": {with(stubDirectory{}, ring), http.MethodGet, needs, "", 403},
		"read with a GET":   {h, http.MethodGet, open, "", 405},
		"no permission":     {with(stubDirectory{}, ring), http.MethodPost, open, `{"reason":"legal_duty"}`, 403},
		"no permission (2)": {with(stubDirectory{}, ring), http.MethodGet, summary, "", 403},
		"no key":            {with(legalCaller{}, sensitive.NewKeyring()), http.MethodPost, open, `{"reason":"legal_duty"}`, 503},
	} {
		if rec = do(tc.h, tc.method, tc.path, tc.body); rec.Code != tc.code || strings.Contains(rec.Body.String(), "step-free") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}
