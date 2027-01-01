package apphttp

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/region"
)

type candidateJobs struct{ appjobs.RegionalJobs }

func (candidateJobs) JobsAccess(context.Context, string, []string, string) (map[string]appjobs.JobAccess, error) {
	return map[string]appjobs.JobAccess{tJob: {JobID: tJob, Code: "JB-1", Title: "Engineer"}}, nil
}

type candidateStore struct {
	got applications.CandidateStoreQuery
}

func (*candidateStore) JobsWithApplications(context.Context, string) ([]string, error) {
	return []string{tJob}, nil
}

func (s *candidateStore) ListCandidates(_ context.Context, _ string, q applications.CandidateStoreQuery) (*applications.CandidatePage, error) {
	s.got = q
	return &applications.CandidatePage{Items: []applications.Candidate{{Name: "Ada", ApplicationID: tApp, JobID: tJob, Stage: "Applied", StageKind: "applied"}}}, nil
}

func (candidateJobs) JobAccess(context.Context, string, string, string) (*appjobs.JobAccess, error) {
	return &appjobs.JobAccess{JobID: tJob, Code: "JB-1", Title: "Engineer", CreatedBy: tUser}, nil
}

func (*candidateStore) OtherApplications(context.Context, string, []string, string, string) ([]applications.PersonApplication, error) {
	return []applications.PersonApplication{{ApplicationID: "other", JobID: tJob, Stage: "Offer", StageKind: "offer"}}, nil
}

func TestListCandidates(t *testing.T) {
	st := &candidateStore{}
	h := appRouter(New(Deps{Callers: stubDirectory{},
		Identify: func(context.Context) (string, region.Region, bool) { return tUser, region.Region("uk"), true },
		Applications: func(region.Region) (*applications.Service, error) {
			return &applications.Service{People: st, Jobs: candidateJobs{}}, nil
		}}))
	qs := url.Values{"tab": {"all"}, "q": {"ada"}, "job": {tJob}, "stage": {"Interview", "Phone, first"}, "source": {"linkedin"},
		"applied_from": {"2026-12-30T00:00:00+01:00"}, "sort": {"name"}, "limit": {"10"},
		"opened": {"false"}, "followed": {"true"}, "tag": {tJob}, "application": {tApp}}
	rec := do(h, http.MethodGet, "/hiring/candidates?"+qs.Encode(), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), `"job_title":"Engineer"`) {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	opened := false
	want := applications.CandidateStoreQuery{VisibleJobs: []string{tJob}, Tab: "all", Sort: "name", Search: "ada", JobIDs: []string{tJob},
		Stages: []string{"interview", "phone, first"}, Sources: []string{"linkedin"}, AppliedFrom: st.got.AppliedFrom, Limit: 11,
		Opened: &opened, ActorID: tUser, Followed: true, TagIDs: []string{tJob}, ApplicationIDs: []string{tApp}}
	if !reflect.DeepEqual(st.got, want) || !st.got.AppliedFrom.Equal(time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)) {
		t.Errorf("%+v", st.got)
	}
	rec = do(h, http.MethodGet, "/jobs/"+tJob+"/applications/"+tApp+"/others", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"application_id":"other"`) || !strings.Contains(rec.Body.String(), `"job_title":"Engineer"`) {
		t.Errorf("others: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{"applied_from=yesterday", "limit=0", "tab=x", "cursor=x", "opened=yes", "followed=1", "tag=x", "application=x"} {
		if rec = do(h, http.MethodGet, "/hiring/candidates?"+bad, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}
