package applications

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/rbac"
)

const (
	jobMine  = "aaaaaaaa-0000-4000-8000-000000000001"
	jobTeam  = "aaaaaaaa-0000-4000-8000-000000000002"
	jobOther = "aaaaaaaa-0000-4000-8000-000000000003"
	jobGone  = "aaaaaaaa-0000-4000-8000-000000000004"
)

// peopleJobs: the caller made one job, is on the team of another and has nothing to do with the third. The fourth
// was deleted, so the job source does not know it.
type peopleJobs struct {
	appjobs.RegionalJobs
	calls int
}

func (j *peopleJobs) JobsAccess(_ context.Context, _ string, ids []string, user string) (map[string]appjobs.JobAccess, error) {
	j.calls++
	all := map[string]appjobs.JobAccess{
		jobMine:  {JobID: jobMine, Code: "JB-1", Title: "Product Designer", CreatedBy: user},
		jobTeam:  {JobID: jobTeam, Code: "JB-2", Title: "data Analyst", CreatedBy: "x", MemberRole: "viewer"},
		jobOther: {JobID: jobOther, Code: "JB-3", Title: "CFO", CreatedBy: "x"},
	}
	out := map[string]appjobs.JobAccess{}
	for _, id := range ids {
		if a, ok := all[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

type peopleStore struct {
	jobs []string
	got  []CandidateStoreQuery
	page CandidatePage
	err  error
	// For OtherApplications: what it was asked with and answers.
	visible []string
	others  []PersonApplication
}

func (s *peopleStore) JobsWithApplications(context.Context, string) ([]string, error) {
	return s.jobs, nil
}

func (s *peopleStore) ListCandidates(_ context.Context, _ string, q CandidateStoreQuery) (*CandidatePage, error) {
	s.got = append(s.got, q)
	p := s.page
	p.Items = append([]Candidate(nil), s.page.Items...)
	return &p, s.err
}

func (s *peopleStore) OtherApplications(_ context.Context, _ string, visible []string, _, _ string) ([]PersonApplication, error) {
	s.visible = visible
	return s.others, s.err
}

func peopleSvc() (*Service, *peopleStore, *peopleJobs) {
	st, j := &peopleStore{jobs: []string{jobOther, jobGone, jobTeam, jobMine}}, &peopleJobs{}
	return &Service{People: st, Jobs: j}, st, j
}

func TestCandidatesAskOnlyForJobsTheCallerCanSee(t *testing.T) {
	ctx := context.Background()
	s, st, j := peopleSvc()
	st.page = CandidatePage{Items: []Candidate{{JobID: jobTeam}}, Counts: &CandidateCounts{}, Options: &CandidateOptions{}}
	page, err := s.ListCandidates(ctx, caller(owner, rbac.JobViewAssigned), CandidateQuery{JobIDs: []string{jobOther}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{jobMine, jobTeam}; !reflect.DeepEqual(st.got[0].VisibleJobs, want) {
		t.Errorf("assigned: %v, want %v", st.got[0].VisibleJobs, want)
	}
	if page.Items[0].JobTitle != "data Analyst" || page.Items[0].JobCode != "JB-2" {
		t.Errorf("job of the row: %+v", page.Items[0])
	}
	if o := page.Options.Jobs; len(o) != 2 || o[0].Title != "data Analyst" || o[1].Title != "Product Designer" {
		t.Errorf("job options, by title and only visible ones: %+v", o)
	}
	if j.calls != 1 {
		t.Errorf("access was looked up %d times", j.calls)
	}
	if _, err = s.ListCandidates(ctx, caller(owner, rbac.JobViewAll), CandidateQuery{}); err != nil {
		t.Fatal(err)
	}
	if want := []string{jobMine, jobTeam, jobOther}; !reflect.DeepEqual(st.got[1].VisibleJobs, want) {
		t.Errorf("view all, without the deleted job: %v", st.got[1].VisibleJobs)
	}
	if _, err = s.ListCandidates(ctx, caller(owner), CandidateQuery{}); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("no permission: %v", err)
	}
	if len(st.got) != 2 {
		t.Error("a refused caller must not reach the store")
	}
}

func (j *peopleJobs) JobAccess(ctx context.Context, tenant, id, user string) (*appjobs.JobAccess, error) {
	all, err := j.JobsAccess(ctx, tenant, []string{id}, user)
	if a, ok := all[id]; ok {
		return &a, err
	}
	return nil, ErrNotFound
}

func TestOtherApplicationsAskOnlyForJobsTheCallerCanSee(t *testing.T) {
	ctx, app := context.Background(), "bbbbbbbb-0000-4000-8000-000000000001"
	s, st, _ := peopleSvc()
	assigned := caller(owner, rbac.JobViewAssigned)
	if got, err := s.OtherApplications(ctx, assigned, jobMine, app); err != nil || got == nil || len(got) != 0 {
		t.Errorf("none: %v, %v; want an empty list", got, err)
	}
	st.others = []PersonApplication{{JobID: jobTeam}}
	got, err := s.OtherApplications(ctx, assigned, jobMine, app)
	if err != nil || len(got) != 1 || got[0].JobTitle != "data Analyst" || got[0].JobCode != "JB-2" {
		t.Errorf("%+v, %v", got, err)
	}
	if want := []string{jobMine, jobTeam}; !reflect.DeepEqual(st.visible, want) {
		t.Errorf("asked for %v, want %v", st.visible, want)
	}
	st.visible = nil
	for what, id := range map[string][2]string{"a job they cannot see": {jobOther, app}, "no such application": {jobMine, "x"}} {
		if _, err = s.OtherApplications(ctx, assigned, id[0], id[1]); !errors.Is(err, ErrNotFound) || st.visible != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestCandidatesWithNothingToSee(t *testing.T) {
	s, st, _ := peopleSvc()
	st.jobs = []string{jobOther}
	page, err := s.ListCandidates(context.Background(), caller(owner, rbac.JobViewAssigned), CandidateQuery{})
	if err != nil || len(st.got) != 0 {
		t.Fatalf("%v, store asked %d times", err, len(st.got))
	}
	if page.Items == nil || *page.Counts != (CandidateCounts{}) || page.Options.Jobs == nil || page.MatchesInOtherTabs {
		t.Errorf("%+v", page)
	}
	if _, err = (&Service{}).ListCandidates(context.Background(), caller(owner, rbac.JobViewAll), CandidateQuery{}); !isCode(err, apperror.CodeServiceUnavailable) {
		t.Errorf("no store: %v", err)
	}
}

func TestCandidatesQueryIsChecked(t *testing.T) {
	s, st, _ := peopleSvc()
	c := caller(owner, rbac.JobViewAll)
	for name, q := range map[string]CandidateQuery{
		"tab": {Tab: "archived"}, "sort": {Sort: "stage"}, "search": {Query: strings.Repeat("é", 101)}, "job": {JobIDs: []string{"1"}},
		"too many": {Stages: make([]string, MaxCandidateFilter+1)}, "cursor": {Cursor: "!!"},
		"cursor time": {Cursor: base64.RawURLEncoding.EncodeToString([]byte("newest|" + app + "|yesterday"))},
	} {
		if _, err := s.ListCandidates(context.Background(), c, q); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(st.got) != 0 {
		t.Fatal("a bad query reached the store")
	}
	if _, err := s.ListCandidates(context.Background(), c, CandidateQuery{Query: "  ada ", Stages: []string{" Phone Screen", ""}, Sources: []string{"Direct"}, Limit: 500}); err != nil {
		t.Fatal(err)
	}
	q := st.got[0]
	if q.Tab != TabActive || q.Sort != SortNewest || q.Search != "ada" || q.Limit != 101 || q.JobIDs != nil ||
		!reflect.DeepEqual(q.Stages, []string{"phone screen"}) || !reflect.DeepEqual(q.Sources, []string{"direct"}) {
		t.Errorf("%+v", q)
	}
}

func TestCandidatesPaging(t *testing.T) {
	s, st, _ := peopleSvc()
	c := caller(owner, rbac.JobViewAll)
	at := time.Date(2026, 12, 1, 9, 0, 0, 123456000, time.UTC)
	second := "44444444-4444-4444-8444-444444444499"
	st.page.Items = []Candidate{{Name: "Ada", ApplicationID: app, SubmittedAt: at}, {Name: "Bob | Co", ApplicationID: second, SubmittedAt: at}, {ApplicationID: job}}
	for _, order := range []string{SortNewest, SortOldest, SortName} {
		st.got = nil
		page, err := s.ListCandidates(context.Background(), c, CandidateQuery{Sort: order, Limit: 2})
		if err != nil || len(page.Items) != 2 || page.NextCursor == "" {
			t.Fatalf("%s: %+v %v", order, page, err)
		}
		raw, _ := base64.RawURLEncoding.DecodeString(page.NextCursor)
		if strings.Contains(string(raw), "Bob") {
			t.Errorf("%s: a name in the cursor: %s", order, raw)
		}
		if _, err = s.ListCandidates(context.Background(), c, CandidateQuery{Sort: order, Limit: 2, Cursor: page.NextCursor}); err != nil {
			t.Fatal(err)
		}
		q := st.got[1]
		if q.AfterID != second || (order != SortName && !q.AfterTime.Equal(at)) {
			t.Errorf("%s: continues from %s %s", order, q.AfterID, q.AfterTime)
		}
		if _, err = s.ListCandidates(context.Background(), c, CandidateQuery{Sort: map[bool]string{true: SortName, false: SortNewest}[order != SortName], Cursor: page.NextCursor}); order != SortNewest && !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%s: a cursor used with another order: %v", order, err)
		}
	}
	st.err = ErrCandidateCursor
	if _, err := s.ListCandidates(context.Background(), c, CandidateQuery{}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("the cursor's application is gone: %v", err)
	}
	st.err = errors.New("boom")
	if _, err := s.ListCandidates(context.Background(), c, CandidateQuery{}); !errors.Is(err, st.err) {
		t.Errorf("a store error: %v", err)
	}
}
