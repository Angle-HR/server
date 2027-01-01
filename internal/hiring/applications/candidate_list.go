package applications

import (
	"context"
	"encoding/base64"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

// ErrNoCandidates: the service has no store for the company's candidates.
var ErrNoCandidates = apperror.New(apperror.CodeServiceUnavailable, "candidates are not available")

// ErrCandidateCursor: the application a page ended with is gone, so the list has no place to continue from.
var ErrCandidateCursor = errors.New("the cursor's application is gone")

// Tabs of the candidates list. A person is in exactly one of Active, Hired and Disqualified, and always in All.
// Interview is the part of Active with an open application in an interview stage.
const (
	TabActive       = "active"
	TabInterview    = "interview"
	TabHired        = "hired"
	TabDisqualified = "disqualified"
	TabAll          = "all"
)

// Orders of the candidates list. Dates are those of the application a row shows.
const (
	SortNewest = "newest"
	SortOldest = "oldest"
	SortName   = "name"
)

// KindWithdrawn is the stage kind of a withdrawn application, which has no stage of its own.
const KindWithdrawn = "withdrawn"

// MaxCandidateFilter is how many values one filter of the candidates list may have.
const MaxCandidateFilter = 100

// CandidateQuery is a request for one page of the company's candidates.
type CandidateQuery struct {
	Tab    string
	Sort   string
	Query  string
	JobIDs []string
	// Stages are stage names, compared without case: every job has its own stages, so ids would not join them up.
	Stages  []string
	Sources []string
	// AppliedFrom keeps applications submitted at or after this time.
	AppliedFrom time.Time
	// Opened keeps applications someone on the team has opened, or those nobody has; nil keeps both.
	Opened *bool
	// Followed keeps the applications the caller follows.
	Followed bool
	// TagIDs keeps applications with any of these tags.
	TagIDs []string
	// ApplicationIDs keeps only these applications.
	ApplicationIDs []string
	Cursor         string
	Limit          int
}

// Candidate is one person: everyone who applied with the same email address, with the application the row shows.
type Candidate struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	// Country is the one given in the application shown, as ISO 3166-1 alpha-2.
	Country string `json:"country"`
	// ApplicationID and JobID are those of the application shown.
	ApplicationID string    `json:"application_id"`
	JobID         string    `json:"job_id"`
	JobCode       string    `json:"job_code"`
	JobTitle      string    `json:"job_title"`
	Stage         string    `json:"stage"`
	StageKind     string    `json:"stage_kind" enums:"applied,shortlisted,interview,offer,hired,disqualified,custom,withdrawn"`
	SubmittedAt   time.Time `json:"submitted_at"`
	// Opened is true once anyone on the team has opened the application.
	Opened bool `json:"opened"`
	// Followed is true when the caller follows the application.
	Followed bool `json:"followed"`
	// CanDecide is true when the caller may move, email and disqualify the applications of this job.
	CanDecide bool `json:"can_decide"`
	// OtherApplications is how many more applications of this person the caller can see.
	OtherApplications int `json:"other_applications"`
	// OtherJobs are the titles of the jobs of those applications, newest first and each once.
	OtherJobs []string `json:"other_jobs"`
	// OtherJobIDs are the ids behind OtherJobs.
	OtherJobIDs []string `json:"-"`
}

// CandidateCounts is the number of people in each tab. Those in Interview are in Active too. Search and filters do not change it.
type CandidateCounts struct {
	Active       int `json:"active"`
	Interview    int `json:"interview"`
	Hired        int `json:"hired"`
	Disqualified int `json:"disqualified"`
	All          int `json:"all"`
}

// CandidateJob is a job the list can be filtered by.
type CandidateJob struct {
	ID    string `json:"id"`
	Code  string `json:"code"`
	Title string `json:"title"`
}

// CandidateStage is a stage the list can be filtered by.
type CandidateStage struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// CandidateOptions is what the filters offer: only what the candidates the caller can see have.
type CandidateOptions struct {
	Jobs    []CandidateJob   `json:"jobs"`
	Stages  []CandidateStage `json:"stages"`
	Sources []string         `json:"sources"`
}

// CandidatePage is one page of candidates. Counts and Options come with the first page only.
type CandidatePage struct {
	Items      []Candidate       `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
	Counts     *CandidateCounts  `json:"counts,omitempty"`
	Options    *CandidateOptions `json:"options,omitempty"`
	// MatchesInOtherTabs: this tab has no match, but the All tab does.
	MatchesInOtherTabs bool `json:"matches_in_other_tabs"`
}

// PersonApplication is one of a person's applications.
type PersonApplication struct {
	ApplicationID string    `json:"application_id"`
	JobID         string    `json:"job_id"`
	JobCode       string    `json:"job_code"`
	JobTitle      string    `json:"job_title"`
	Stage         string    `json:"stage"`
	StageKind     string    `json:"stage_kind" enums:"applied,shortlisted,interview,offer,hired,disqualified,custom,withdrawn"`
	SubmittedAt   time.Time `json:"submitted_at"`
}

// CandidateStoreQuery is a CandidateQuery the service has checked.
type CandidateStoreQuery struct {
	// VisibleJobs is every job the caller may see; nothing outside it is read.
	VisibleJobs []string
	Tab, Sort   string
	Search      string
	// JobIDs is the job filter, nil when there is none.
	JobIDs      []string
	Stages      []string
	Sources     []string
	AppliedFrom time.Time
	Opened      *bool
	// ActorID is the caller, for Followed and Candidate.Followed.
	ActorID  string
	Followed bool
	TagIDs   []string
	// ApplicationIDs is the application filter, nil when there is none.
	ApplicationIDs []string
	// AfterID and AfterTime are the position to continue from; AfterID is empty on the first page, AfterTime is not
	// set when sorting by name.
	AfterID   string
	AfterTime time.Time
	Limit     int
}

// CandidateListStore reads candidates across jobs.
type CandidateListStore interface {
	// JobsWithApplications lists the ids of the company's jobs that have an application.
	JobsWithApplications(ctx context.Context, tenantID string) ([]string, error)
	// ListCandidates returns one page. Counts, options and MatchesInOtherTabs are set on the first page only; job
	// codes and titles are left to the caller.
	ListCandidates(ctx context.Context, tenantID string, q CandidateStoreQuery) (*CandidatePage, error)
	// OtherApplications returns the applications to the visible jobs of the person behind an application, without that
	// one: open ones first, then the newest. Job codes and titles are left to the caller. ErrNotFound when the job has
	// no such application.
	OtherApplications(ctx context.Context, tenantID string, visibleJobs []string, jobID, appID string) ([]PersonApplication, error)
}

// visibleJobs is every job with applications that the caller can see: their access by id, and the ids in order.
func (s *Service) visibleJobs(ctx context.Context, c Caller) (map[string]JobAccess, []string, error) {
	visible := []string{}
	ids, err := s.People.JobsWithApplications(ctx, c.OrgID)
	if err != nil || len(ids) == 0 {
		return nil, visible, err
	}
	jobs, err := s.Jobs.JobsAccess(ctx, c.OrgID, ids, c.UserID)
	if err != nil {
		return nil, nil, err
	}
	for id, a := range jobs {
		if canSee(c, &a) {
			visible = append(visible, id)
		}
	}
	sort.Strings(visible)
	return jobs, visible, nil
}

// OtherApplications lists the other applications of the person behind one, for the jobs the caller can see.
func (s *Service) OtherApplications(ctx context.Context, c Caller, jobID, appID string) ([]PersonApplication, error) {
	if s.People == nil {
		return nil, ErrNoCandidates
	}
	if _, err := s.access(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !formschema.IsUUID(appID) {
		return nil, ErrNotFound
	}
	jobs, visible, err := s.visibleJobs(ctx, c)
	if err != nil {
		return nil, err
	}
	out, err := s.People.OtherApplications(ctx, c.OrgID, visible, jobID, appID)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []PersonApplication{}
	}
	for i := range out {
		a := jobs[out[i].JobID]
		out[i].JobCode, out[i].JobTitle = a.Code, a.Title
	}
	return out, nil
}

// ListCandidates lists the people who applied to any job the caller can see, one row per person. Applications of other
// jobs count nowhere: not in rows, tabs, counts, search or the number of other applications.
func (s *Service) ListCandidates(ctx context.Context, c Caller, q CandidateQuery) (*CandidatePage, error) {
	if s.People == nil {
		return nil, ErrNoCandidates
	}
	if !has(c, rbac.JobViewAll) && !has(c, rbac.JobViewAssigned) {
		return nil, forbidden("you cannot view candidates")
	}
	sq, err := candidateStoreQuery(q)
	if err != nil {
		return nil, err
	}
	first := sq.AfterID == ""
	jobs, visible, err := s.visibleJobs(ctx, c)
	if err != nil {
		return nil, err
	}
	sq.VisibleJobs, sq.ActorID = visible, c.UserID
	if len(sq.VisibleJobs) == 0 {
		page := &CandidatePage{Items: []Candidate{}}
		if first {
			page.Counts = &CandidateCounts{}
			page.Options = &CandidateOptions{Jobs: []CandidateJob{}, Stages: []CandidateStage{}, Sources: []string{}}
		}
		return page, nil
	}

	limit := sq.Limit
	sq.Limit++
	page, err := s.People.ListCandidates(ctx, c.OrgID, sq)
	if errors.Is(err, ErrCandidateCursor) {
		return nil, invalid("cursor", "invalid cursor")
	}
	if err != nil {
		return nil, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.NextCursor = candidateCursor(sq.Sort, page.Items[limit-1])
	}
	if page.Items == nil {
		page.Items = []Candidate{}
	}
	for i := range page.Items {
		a := jobs[page.Items[i].JobID]
		page.Items[i].JobCode, page.Items[i].JobTitle, page.Items[i].CanDecide = a.Code, a.Title, canDecide(c, &a)
		page.Items[i].OtherJobs = make([]string, 0, len(page.Items[i].OtherJobIDs))
		for _, id := range page.Items[i].OtherJobIDs {
			page.Items[i].OtherJobs = append(page.Items[i].OtherJobs, jobs[id].Title)
		}
	}
	if page.Options != nil {
		page.Options.Jobs = make([]CandidateJob, 0, len(sq.VisibleJobs))
		for _, id := range sq.VisibleJobs {
			page.Options.Jobs = append(page.Options.Jobs, CandidateJob{ID: id, Code: jobs[id].Code, Title: jobs[id].Title})
		}
		sort.SliceStable(page.Options.Jobs, func(i, j int) bool {
			return strings.ToLower(page.Options.Jobs[i].Title) < strings.ToLower(page.Options.Jobs[j].Title)
		})
	}
	return page, nil
}

func candidateStoreQuery(q CandidateQuery) (CandidateStoreQuery, error) {
	sq := CandidateStoreQuery{Tab: q.Tab, Sort: q.Sort, Search: strings.TrimSpace(q.Query), AppliedFrom: q.AppliedFrom,
		Opened: q.Opened, Followed: q.Followed, Limit: q.Limit}
	if sq.Tab == "" {
		sq.Tab = TabActive
	}
	if !contains([]string{TabActive, TabInterview, TabHired, TabDisqualified, TabAll}, sq.Tab) {
		return sq, invalid("tab", "tab must be active, interview, hired, disqualified or all")
	}
	if sq.Sort == "" {
		sq.Sort = SortNewest
	}
	if !contains([]string{SortNewest, SortOldest, SortName}, sq.Sort) {
		return sq, invalid("sort", "sort must be newest, oldest or name")
	}
	if len([]rune(sq.Search)) > 100 {
		return sq, invalid("q", "search text is too long")
	}
	for _, f := range []struct {
		path string
		n    int
	}{{"job", len(q.JobIDs)}, {"stage", len(q.Stages)}, {"source", len(q.Sources)}, {"tag", len(q.TagIDs)}, {"application", len(q.ApplicationIDs)}} {
		if f.n > MaxCandidateFilter {
			return sq, invalid(f.path, "too many values")
		}
	}
	for _, id := range q.JobIDs {
		if !formschema.IsUUID(id) {
			return sq, invalid("job", "unknown job")
		}
		sq.JobIDs = append(sq.JobIDs, id)
	}
	for _, id := range q.TagIDs {
		if !formschema.IsUUID(id) {
			return sq, invalid("tag", "unknown tag")
		}
		sq.TagIDs = append(sq.TagIDs, id)
	}
	for _, id := range q.ApplicationIDs {
		if !formschema.IsUUID(id) {
			return sq, invalid("application", "unknown application")
		}
		sq.ApplicationIDs = append(sq.ApplicationIDs, id)
	}
	for _, v := range q.Stages {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			sq.Stages = append(sq.Stages, v)
		}
	}
	for _, v := range q.Sources {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			sq.Sources = append(sq.Sources, v)
		}
	}
	if sq.Limit <= 0 {
		sq.Limit = 25
	}
	if sq.Limit > 100 {
		sq.Limit = 100
	}
	if q.Cursor != "" {
		var err error
		if sq.AfterID, sq.AfterTime, err = decodeCandidateCursor(sq.Sort, q.Cursor); err != nil {
			return sq, invalid("cursor", "invalid cursor")
		}
	}
	return sq, nil
}

// The cursor of the candidates list is "sort|application id|submitted at". The sort is in it so that a cursor is not
// used with another order. Sorted by name it has no time, and the name itself stays out: request addresses are logged.
func candidateCursor(order string, last Candidate) string {
	at := ""
	if order != SortName {
		at = last.SubmittedAt.UTC().Format(time.RFC3339Nano)
	}
	return base64.RawURLEncoding.EncodeToString([]byte(order + "|" + last.ApplicationID + "|" + at))
}

func decodeCandidateCursor(order, c string) (id string, at time.Time, err error) {
	bad := errors.New("invalid cursor")
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", at, bad
	}
	parts := strings.SplitN(string(raw), "|", 3)
	if len(parts) != 3 || parts[0] != order || !formschema.IsUUID(parts[1]) {
		return "", at, bad
	}
	if order != SortName {
		if at, err = time.Parse(time.RFC3339Nano, parts[2]); err != nil {
			return "", at, bad
		}
	}
	return parts[1], at, nil
}
