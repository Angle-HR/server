package applications

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

const job2 = "77777777-7777-4777-8777-777777777777"

type twoJobs struct {
	appjobs.RegionalJobs
	jobs      map[string]*JobAccess
	questions []formschema.FormQuestion
	declared  map[string][]formschema.Declaration
}

func (j twoJobs) JobAccess(_ context.Context, _, jobID, _ string) (*JobAccess, error) {
	a, ok := j.jobs[jobID]
	if !ok {
		return nil, apperror.ErrNotFound
	}
	c := *a
	return &c, nil
}

func (j twoJobs) FrozenQuestions(context.Context, string, string, int) ([]formschema.FormQuestion, error) {
	return j.questions, nil
}

func (j twoJobs) JobDeclarations(_ context.Context, _, jobID string) ([]formschema.Declaration, error) {
	return j.declared[jobID], nil
}

type fakeCandidates struct {
	state   CandidateState
	edits   []EditChange
	moves   []JobChange
	undos   []UndoJob
	copies  []CopyChange
	trashed []TrashChange
	restore []TrashChange
}

func (f *fakeCandidates) CandidateState(context.Context, string, string, string) (*CandidateState, error) {
	s := f.state
	return &s, nil
}
func (f *fakeCandidates) EditCandidate(_ context.Context, _ string, in EditChange) ([]FieldChange, error) {
	f.edits = append(f.edits, in)
	return []FieldChange{}, nil
}
func (f *fakeCandidates) ChangeJob(_ context.Context, _ string, in JobChange) error {
	f.moves = append(f.moves, in)
	return nil
}
func (f *fakeCandidates) UndoJobChange(_ context.Context, _ string, in UndoJob) error {
	f.undos = append(f.undos, in)
	return nil
}
func (f *fakeCandidates) CopyFiles(context.Context, string, string, string, string) ([]CopyFile, error) {
	return []CopyFile{{ID: file, JobID: job, ContentType: "application/pdf", Size: 3}}, nil
}
func (f *fakeCandidates) CopyApplication(_ context.Context, _ string, in CopyChange) error {
	f.copies = append(f.copies, in)
	return nil
}
func (f *fakeCandidates) TrashApplication(_ context.Context, _ string, in TrashChange) error {
	f.trashed = append(f.trashed, in)
	return nil
}
func (f *fakeCandidates) RestoreApplication(_ context.Context, _ string, in TrashChange) error {
	f.restore = append(f.restore, in)
	return nil
}

type memBlobs struct {
	objects map[string][]byte
	sizes   []int64
}

func (m *memBlobs) Open(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := m.objects[key]
	if !ok {
		return nil, errors.New("missing")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (m *memBlobs) Put(_ context.Context, key string, r io.Reader, size int64, _ string) error {
	m.sizes = append(m.sizes, size)
	b, err := io.ReadAll(r)
	m.objects[key] = b
	return err
}
func (m *memBlobs) Delete(_ context.Context, key string) error {
	delete(m.objects, key)
	return nil
}

var testNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// candidateSvc: owner created both jobs; `role` is the caller's role on them when the caller is someone else.
func candidateSvc(role string) (*Service, *fakeCandidates, *memBlobs) {
	jobs := twoJobs{jobs: map[string]*JobAccess{
		job:  {JobID: job, Title: "Engineer", Status: formschema.StatusPublished, CreatedBy: owner, MemberRole: role},
		job2: {JobID: job2, Title: "Designer", Status: formschema.StatusPublished, CreatedBy: owner, MemberRole: role},
	}, questions: []formschema.FormQuestion{
		{ID: "q1", Section: "personal_information", Type: "short_text", SystemKey: "full_name"},
		{ID: "q2", Section: "personal_information", Type: "email", SystemKey: "email"},
		{ID: "q3", Section: "personal_information", Type: "phone_number"},
	}}
	fc := &fakeCandidates{state: CandidateState{Status: StatusInReview, Email: "ada@x.test"}}
	blobs := &memBlobs{objects: map[string][]byte{"f/" + tenant + "/" + job + "/" + file: []byte("pdf")}}
	return &Service{Jobs: jobs, Candidates: fc, Blobs: blobs, Now: func() time.Time { return testNow }}, fc, blobs
}

func TestEditCandidateChecksAndFindsQuestions(t *testing.T) {
	svc, fc, _ := candidateSvc("")
	c := caller(owner, rbac.JobViewAssigned)
	if _, err := svc.EditCandidate(context.Background(), c, job, app, CandidateFields{Name: "  Ada   King ", Email: " ADA@X.test ", Phone: "+44 7700 900123"}); err != nil {
		t.Fatal(err)
	}
	in := fc.edits[0]
	if in.Fields.Name != "Ada King" || in.Fields.Email != "ada@x.test" || in.Fields.Phone != "+447700900123" ||
		in.NameQuestion != "q1" || in.EmailQuestion != "q2" || in.PhoneQuestion != "q3" {
		t.Errorf("edit: %+v", in)
	}
	for _, f := range []CandidateFields{{Name: "", Email: "a@x.test"}, {Name: "A", Email: "nope"}, {Name: "A", Email: "a@x.test", Phone: "0770"}} {
		if _, err := svc.EditCandidate(context.Background(), c, job, app, f); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%+v: %v", f, err)
		}
	}
	viewer := caller(other, rbac.JobViewAll)
	if _, err := svc.EditCandidate(context.Background(), viewer, job, app, CandidateFields{Name: "A", Email: "a@x.test"}); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("a viewer edits: %v", err)
	}
	svc.Jobs = twoJobs{jobs: svc.Jobs.(twoJobs).jobs}
	if _, err := svc.EditCandidate(context.Background(), c, job, app, CandidateFields{Name: "A", Email: "a@x.test", Phone: "+447700900123"}); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("a phone without a phone question: %v", err)
	}
}

func TestChangeJobRules(t *testing.T) {
	ctx := context.Background()
	svc, fc, _ := candidateSvc("")
	c := caller(owner, rbac.JobViewAssigned)
	if err := svc.ChangeJob(ctx, c, job, app, job2); err != nil {
		t.Fatal(err)
	}
	if m := fc.moves[0]; m.FromJob != "Engineer" || m.ToJob != "Designer" || m.EmailHMAC != "" {
		t.Errorf("move: %+v", m)
	}
	for _, tc := range []struct {
		name  string
		state CandidateState
		want  error
	}{
		{"withdrawn", CandidateState{Status: StatusWithdrawn}, ErrInvalidTransition},
		{"hired", CandidateState{Status: StatusHired}, ErrInvalidTransition},
		{"flagged", CandidateState{Status: StatusFlagged}, ErrReviewRequired},
		{"offer out", CandidateState{Status: StatusInReview, LiveOffer: true}, ErrOfferLive},
	} {
		fc.state = tc.state
		if err := svc.ChangeJob(ctx, c, job, app, job2); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	fc.state = CandidateState{Status: StatusRejected}
	if err := svc.ChangeJob(ctx, c, job, app, job2); err != nil {
		t.Errorf("a disqualified candidate moves: %v", err)
	}
	if err := svc.ChangeJob(ctx, c, job, app, job); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("same job: %v", err)
	}
	svc.Jobs.(twoJobs).jobs[job2].Status = formschema.StatusClosed
	if err := svc.ChangeJob(ctx, c, job, app, job2); !errors.Is(err, ErrJobNotOpen) {
		t.Errorf("closed job: %v", err)
	}
	svc.Jobs.(twoJobs).jobs[job2].Status = formschema.StatusPaused
	// A recruiter on this job only.
	svc.Jobs.(twoJobs).jobs[job2].MemberRole = ""
	rec := caller(other, rbac.JobViewAssigned)
	svc.Jobs.(twoJobs).jobs[job].MemberRole = "recruiter"
	if err := svc.ChangeJob(ctx, rec, job, app, job2); !isCode(err, apperror.CodeValidationError) {
		t.Errorf("into a job they cannot see: %v", err)
	}
}

func TestUndoChangeJobWindowAndMover(t *testing.T) {
	ctx := context.Background()
	svc, fc, _ := candidateSvc("recruiter")
	mover := caller(other, rbac.JobViewAssigned)
	fc.state.Move = &Move{FromJobID: job, MovedBy: other, MovedAt: testNow.Add(-10 * time.Minute)}
	if err := svc.UndoChangeJob(ctx, mover, job2, app); err != nil {
		t.Fatal(err)
	}
	if u := fc.undos[0]; u.FromJobID != job || u.JobID != job2 || u.FromJob != "Engineer" || u.ToJob != "Designer" {
		t.Errorf("undo: %+v", u)
	}
	someone := caller("88888888-8888-4888-8888-888888888888", rbac.JobViewAssigned)
	if err := svc.UndoChangeJob(ctx, someone, job2, app); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("somebody else's move: %v", err)
	}
	admin := caller(owner, rbac.JobViewAll, rbac.JobManageAny)
	if err := svc.UndoChangeJob(ctx, admin, job2, app); err != nil {
		t.Errorf("an admin takes it back: %v", err)
	}
	fc.state.Move.MovedAt = testNow.Add(-UndoWindow - time.Second)
	if err := svc.UndoChangeJob(ctx, mover, job2, app); !errors.Is(err, ErrNothingToUndo) {
		t.Errorf("too late: %v", err)
	}
	fc.state.Move = nil
	if err := svc.UndoChangeJob(ctx, mover, job2, app); !errors.Is(err, ErrNothingToUndo) {
		t.Errorf("no move: %v", err)
	}
}

func TestCopyApplicationCopiesFiles(t *testing.T) {
	svc, fc, blobs := candidateSvc("")
	c := caller(owner, rbac.JobViewAssigned)
	id, err := svc.CopyApplication(context.Background(), c, job, app, job2)
	if err != nil {
		t.Fatal(err)
	}
	cp := fc.copies[0]
	if cp.NewID != id || len(cp.Files) != 1 || cp.Files[0].NewID == "" {
		t.Fatalf("copy: %+v", cp)
	}
	if string(blobs.objects["f/"+tenant+"/"+job2+"/"+cp.Files[0].NewID]) != "pdf" || blobs.sizes[0] != 3 {
		t.Errorf("file copied: %v %v", blobs.objects, blobs.sizes)
	}
	fc.state.Status = StatusWithdrawn
	if _, err = svc.CopyApplication(context.Background(), c, job, app, job2); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("withdrawn: %v", err)
	}
	fc.state.Status = StatusFlagged
	if _, err = svc.CopyApplication(context.Background(), c, job, app, job2); !errors.Is(err, ErrReviewRequired) {
		t.Errorf("flagged: %v", err)
	}
	// Seeing this job is not enough to put the candidate in front of another team.
	fc.state.Status = StatusInReview
	jobs := svc.Jobs.(twoJobs).jobs
	jobs[job].MemberRole = ""
	jobs[job2].MemberRole = "recruiter"
	if _, err = svc.CopyApplication(context.Background(), caller(other, rbac.JobViewAll), job, app, job2); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("a viewer of this job copies: %v", err)
	}
}

func TestDeleteNeedsManageAnyOrOwnCopy(t *testing.T) {
	ctx := context.Background()
	svc, fc, _ := candidateSvc("recruiter")
	rec := caller(other, rbac.JobViewAssigned)
	if err := svc.DeleteApplication(ctx, rec, job, app); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("a recruiter deletes: %v", err)
	}
	at := testNow.Add(-5 * time.Minute)
	fc.state.CopiedBy, fc.state.CopiedAt = other, &at
	if err := svc.DeleteApplication(ctx, rec, job, app); err != nil {
		t.Errorf("Undo of their own copy: %v", err)
	}
	late := testNow.Add(-UndoWindow - time.Minute)
	fc.state.CopiedAt = &late
	if err := svc.DeleteApplication(ctx, rec, job, app); !isCode(err, apperror.CodeForbidden) {
		t.Errorf("their copy, too late: %v", err)
	}
	admin := caller(owner, rbac.JobViewAll, rbac.JobManageAny)
	if err := svc.DeleteApplication(ctx, admin, job, app); err != nil {
		t.Errorf("admin: %v", err)
	}
	fc.state.LiveOffer = true
	if err := svc.DeleteApplication(ctx, admin, job, app); !errors.Is(err, ErrOfferLive) {
		t.Errorf("offer out: %v", err)
	}
	if err := svc.RestoreApplication(ctx, rec, job, app); err != nil || !fc.restore[0].OnlyOwn {
		t.Errorf("a recruiter restores their own only: %v %+v", err, fc.restore)
	}
	if err := svc.RestoreApplication(ctx, admin, job, app); err != nil || fc.restore[1].OnlyOwn {
		t.Errorf("admin restores any: %v", err)
	}
}

func TestPermissionsOnDetail(t *testing.T) {
	a := &JobAccess{CreatedBy: owner}
	if p := permissionsOn(caller(owner, rbac.JobViewAssigned), a); !p.CanEdit || !p.CanChangeJob || p.CanDelete {
		t.Errorf("creator: %+v", p)
	}
	if p := permissionsOn(caller(other, rbac.JobViewAll, rbac.JobManageAny), a); !p.CanDelete {
		t.Errorf("admin: %+v", p)
	}
	if p := permissionsOn(caller(other, rbac.JobViewAll), a); p.CanEdit || p.CanDelete {
		t.Errorf("viewer: %+v", p)
	}
}
