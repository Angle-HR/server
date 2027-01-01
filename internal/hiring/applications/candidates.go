package applications

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Angle-HR/server/internal/hiring/uploads"
	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

// What the hiring team changes about a candidate besides the pipeline: their name, email and phone; the job they are
// in (moved, or copied to another as well); and deleting them.
//
//   - Editing and moving need the right to decide the application (canDecide); a move needs it on both jobs, and the
//     other job must be published or paused. A copy needs the same: it puts the candidate's data in front of the
//     other job's team.
//   - Deleting needs job.manage_any. A deleted application is hidden at once, kept 30 days so it can be restored,
//     then erased by the retention task with its files.
//   - Every one of them can be undone for a short while (UndoWindow), as the hiring screens offer Undo: a move is
//     put back by whoever may move it, a copy is taken back by whoever made it.
//   - Withdrawn and hired candidates stay where they are: a withdrawal is the candidate's own, and a hire is undone
//     through the pipeline first. A flagged one is reviewed first. One with an offer still out keeps it, so the offer
//     is withdrawn first. A disqualified candidate can be moved: they are reopened in the other job.

// UndoWindow is how long a move, or a copy, can be taken back by the person who may make it.
const UndoWindow = 15 * time.Minute

// DeleteKeep is how long a deleted application can be restored before the retention task erases it.
const DeleteKeep = 30 * 24 * time.Hour

// Errors.
var (
	// ErrEmailTaken: another candidate of the job has that email address.
	ErrEmailTaken = errors.New("applications: someone else in this job has that email address")
	// ErrAlreadyApplied: the candidate is already in the other job.
	ErrAlreadyApplied = errors.New("applications: they have already applied to that job")
	// ErrNothingToUndo: there is no move of the application to take back, or it is too late to.
	ErrNothingToUndo = errors.New("applications: there is no move to undo")
	// ErrJobNotOpen: the other job is neither published nor paused.
	ErrJobNotOpen = errors.New("applications: that job is not open")
	// ErrNotDeleted: the application is not deleted, or no longer restorable.
	ErrNotDeleted = errors.New("applications: that application is not deleted")
)

// CandidateFields are the candidate's details the team can put right.
type CandidateFields struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	// Phone is in E.164, or "" for none.
	Phone string `json:"phone"`
}

// FieldChange is one detail an edit changed, as the timeline shows it.
type FieldChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// CandidateState is an application as these changes need it.
type CandidateState struct {
	Status      string
	Email       string
	FormID      string
	FormVersion int
	// LiveOffer is true while an offer is a draft or out with the candidate.
	LiveOffer bool
	CopiedBy  string
	CopiedAt  *time.Time
	DeletedBy string
	// Move is the last move of the application into this job, nil when it has none.
	Move *Move
}

// Move is how an application came to its job from another.
type Move struct {
	FromJobID string
	MovedBy   string
	MovedAt   time.Time
}

// EditChange is an edit, after validation. The question ids are those of the application's form; "" when the form
// has no such question.
type EditChange struct {
	JobID, AppID, ActorID string
	Fields                CandidateFields
	NameQuestion          string
	EmailQuestion         string
	PhoneQuestion         string
}

// JobChange moves an application to another job, into its Applied stage.
type JobChange struct {
	AppID, FromJobID, ToJobID, ActorID string
	FromJob, ToJob                     string // the jobs' titles, for the timeline
	Now                                time.Time
	// EmailHMAC is the candidate's reapply key: a rejection's block is lifted by the move, and put back by Undo.
	EmailHMAC string
	// DeclaredCategories are the special categories the new job declares. Answers of any other are erased.
	DeclaredCategories []string
}

// UndoJob takes back the last move of an application. JobID is where it is now; MovedAt is the move's, so that a
// move made since is not the one taken back.
type UndoJob struct {
	AppID, JobID, FromJobID, ActorID string
	FromJob, ToJob                   string
	MovedAt, Now                     time.Time
	EmailHMAC                        string
}

// CopyFile is a file of the application and the id of its copy.
type CopyFile struct {
	ID, JobID, ContentType string
	// Size is the file's length in bytes, -1 when unknown.
	Size  int64
	NewID string
}

// CopyChange makes a copy of an application in another job. Its files are already copied in the bucket.
type CopyChange struct {
	AppID, FromJobID, ToJobID, ActorID, NewID string
	FromJob, ToJob                            string
	Now                                       time.Time
	Files                                     []CopyFile
}

// TrashChange deletes or restores an application.
type TrashChange struct {
	JobID, AppID, ActorID string
	Now                   time.Time
	// OnlyOwn restores the application only if ActorID deleted it.
	OnlyOwn bool
}

// CandidateStore keeps these changes.
type CandidateStore interface {
	CandidateState(ctx context.Context, tenantID, jobID, appID string) (*CandidateState, error)
	EditCandidate(ctx context.Context, tenantID string, in EditChange) ([]FieldChange, error)
	ChangeJob(ctx context.Context, tenantID string, in JobChange) error
	UndoJobChange(ctx context.Context, tenantID string, in UndoJob) error
	// CopyFiles lists the files of an application to copy, and refuses with ErrAlreadyApplied when the candidate is
	// already in the other job.
	CopyFiles(ctx context.Context, tenantID, fromJobID, appID, toJobID string) ([]CopyFile, error)
	CopyApplication(ctx context.Context, tenantID string, in CopyChange) error
	TrashApplication(ctx context.Context, tenantID string, in TrashChange) error
	RestoreApplication(ctx context.Context, tenantID string, in TrashChange) error
}

// Blobs copies a file of an application. uploads.Storage implements it.
type Blobs interface {
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Delete(ctx context.Context, key string) error
}

var _ Blobs = uploads.Storage(nil)

// Permissions is what the caller may do with one application, for the client to offer.
type Permissions struct {
	CanEdit      bool `json:"can_edit"`
	CanChangeJob bool `json:"can_change_job"`
	CanDelete    bool `json:"can_delete"`
}

func canDelete(c Caller, a *JobAccess) bool { return canSee(c, a) && has(c, rbac.JobManageAny) }

func permissionsOn(c Caller, a *JobAccess) Permissions {
	d := canDecide(c, a)
	return Permissions{CanEdit: d, CanChangeJob: d, CanDelete: canDelete(c, a)}
}

func (s *Service) candidates() (CandidateStore, error) {
	if s.Candidates == nil {
		return nil, ErrNoPipeline
	}
	return s.Candidates, nil
}

// EditCandidate puts right a candidate's name, email and phone. It returns what changed; an edit that changes nothing
// returns an empty list and writes nothing.
func (s *Service) EditCandidate(ctx context.Context, c Caller, jobID, appID string, f CandidateFields) ([]FieldChange, error) {
	cs, err := s.candidates()
	if err != nil {
		return nil, err
	}
	a, err := s.access(ctx, c, jobID)
	if err != nil {
		return nil, err
	}
	if !formschema.IsUUID(appID) {
		return nil, ErrNotFound
	}
	if !canDecide(c, a) {
		return nil, forbidden("you cannot change this candidate")
	}
	f.Name = strings.Join(strings.Fields(f.Name), " ")
	f.Email = strings.ToLower(strings.TrimSpace(f.Email))
	f.Phone = strings.ReplaceAll(strings.TrimSpace(f.Phone), " ", "")
	switch {
	case f.Name == "":
		return nil, invalid("name", "a candidate needs a name")
	case len([]rune(f.Name)) > 200:
		return nil, invalid("name", "the name is too long")
	case !validEmail(f.Email):
		return nil, invalid("email", "enter a valid email address")
	case f.Phone != "" && !validE164(f.Phone):
		return nil, invalid("phone", "enter the phone number with its country code, e.g. +447700900123")
	}
	st, err := cs.CandidateState(ctx, c.OrgID, jobID, appID)
	if err != nil {
		return nil, err
	}
	questions, err := s.Jobs.FrozenQuestions(ctx, c.OrgID, st.FormID, st.FormVersion)
	if err != nil {
		return nil, fmt.Errorf("applications: form of application: %w", err)
	}
	in := EditChange{JobID: jobID, AppID: appID, ActorID: c.UserID, Fields: f}
	for _, q := range questions {
		switch {
		case q.SystemKey == "full_name":
			in.NameQuestion = q.ID
		case q.SystemKey == "email":
			in.EmailQuestion = q.ID
		case q.Type == "phone_number" && q.Section == "personal_information" && in.PhoneQuestion == "":
			in.PhoneQuestion = q.ID
		}
	}
	if in.PhoneQuestion == "" && f.Phone != "" {
		return nil, invalid("phone", "this job's application form has no phone number")
	}
	return cs.EditCandidate(ctx, c.OrgID, in)
}

// ChangeJob moves an application to another job of the company, into its Applied stage. Its notes, emails,
// interviews, tags and timeline go with it.
func (s *Service) ChangeJob(ctx context.Context, c Caller, jobID, appID, toJobID string) error {
	cs, from, to, err := s.twoJobs(ctx, c, jobID, appID, toJobID)
	if err != nil {
		return err
	}
	if !canDecide(c, from) {
		return forbidden("you cannot move this candidate")
	}
	st, err := cs.CandidateState(ctx, c.OrgID, jobID, appID)
	if err != nil {
		return err
	}
	if err = movable(st); err != nil {
		return err
	}
	declared, err := s.Jobs.JobDeclarations(ctx, c.OrgID, toJobID)
	if err != nil {
		return fmt.Errorf("applications: special categories of the new job: %w", err)
	}
	categories := make([]string, 0, len(declared))
	for _, d := range declared {
		categories = append(categories, d.Category)
	}
	return cs.ChangeJob(ctx, c.OrgID, JobChange{AppID: appID, FromJobID: jobID, ToJobID: toJobID, ActorID: c.UserID,
		FromJob: from.Title, ToJob: to.Title, Now: s.now(), EmailHMAC: s.Hasher.Hash(c.OrgID, st.Email),
		DeclaredCategories: categories})
}

// UndoChangeJob takes back the last move of an application, asked of the job it is in now. It goes back to the stage
// and status it had, its decision included. Whoever may decide it in both jobs can, within UndoWindow of the move;
// only the person who made the move, unless they manage every job.
func (s *Service) UndoChangeJob(ctx context.Context, c Caller, jobID, appID string) error {
	cs, err := s.candidates()
	if err != nil {
		return err
	}
	to, err := s.access(ctx, c, jobID)
	if err != nil {
		return err
	}
	if !formschema.IsUUID(appID) {
		return ErrNotFound
	}
	if !canDecide(c, to) {
		return forbidden("you cannot move this candidate")
	}
	st, err := cs.CandidateState(ctx, c.OrgID, jobID, appID)
	if err != nil {
		return err
	}
	now := s.now()
	if st.Move == nil || now.Sub(st.Move.MovedAt) > UndoWindow {
		return ErrNothingToUndo
	}
	if st.Move.MovedBy != c.UserID && !has(c, rbac.JobManageAny) {
		return forbidden("only the person who moved them can move them back")
	}
	from, err := s.access(ctx, c, st.Move.FromJobID)
	if errors.Is(err, ErrNotFound) {
		return ErrNothingToUndo
	}
	if err != nil {
		return err
	}
	if !canDecide(c, from) {
		return forbidden("you cannot move candidates into that job")
	}
	if st.LiveOffer {
		return ErrOfferLive
	}
	return cs.UndoJobChange(ctx, c.OrgID, UndoJob{AppID: appID, JobID: jobID, FromJobID: st.Move.FromJobID, ActorID: c.UserID,
		FromJob: from.Title, ToJob: to.Title, MovedAt: st.Move.MovedAt, Now: now, EmailHMAC: s.Hasher.Hash(c.OrgID, st.Email)})
}

// CopyApplication adds a copy of an application to another job's Applied stage, with what the candidate sent (their
// answers and files) and nothing the team added. It returns the copy's id.
func (s *Service) CopyApplication(ctx context.Context, c Caller, jobID, appID, toJobID string) (string, error) {
	cs, from, to, err := s.twoJobs(ctx, c, jobID, appID, toJobID)
	if err != nil {
		return "", err
	}
	if !canDecide(c, from) {
		return "", forbidden("you cannot copy this candidate")
	}
	st, err := cs.CandidateState(ctx, c.OrgID, jobID, appID)
	if err != nil {
		return "", err
	}
	// A withdrawal is the candidate's own. A flagged application is reviewed first: the copy starts unflagged, so
	// copying it would skip the review.
	switch st.Status {
	case StatusWithdrawn:
		return "", ErrInvalidTransition
	case StatusFlagged:
		return "", ErrReviewRequired
	}
	files, err := cs.CopyFiles(ctx, c.OrgID, jobID, appID, toJobID)
	if err != nil {
		return "", err
	}
	if len(files) > 0 && s.Blobs == nil {
		return "", errors.New("applications: file storage is not configured")
	}
	var made []string
	undo := func() {
		for _, key := range made {
			_ = s.Blobs.Delete(context.WithoutCancel(ctx), key)
		}
	}
	for i := range files {
		files[i].NewID = uuid.NewString()
		key := uploads.FinalKey(c.OrgID, toJobID, files[i].NewID)
		if err = s.copyBlob(ctx, uploads.FinalKey(c.OrgID, files[i].JobID, files[i].ID), key, files[i]); err != nil {
			undo()
			return "", err
		}
		made = append(made, key)
	}
	in := CopyChange{AppID: appID, FromJobID: jobID, ToJobID: toJobID, ActorID: c.UserID, NewID: uuid.NewString(),
		FromJob: from.Title, ToJob: to.Title, Now: s.now(), Files: files}
	if err = cs.CopyApplication(ctx, c.OrgID, in); err != nil {
		undo()
		return "", err
	}
	return in.NewID, nil
}

// copyBlob streams one file to its copy. The size is passed on: without it the S3 client buffers a multipart upload
// sized for the largest object S3 allows.
func (s *Service) copyBlob(ctx context.Context, from, to string, f CopyFile) error {
	r, err := s.Blobs.Open(ctx, from)
	if err != nil {
		return fmt.Errorf("applications: read file to copy: %w", err)
	}
	defer func() { _ = r.Close() }()
	if err = s.Blobs.Put(ctx, to, r, f.Size, f.ContentType); err != nil {
		return fmt.Errorf("applications: copy file: %w", err)
	}
	return nil
}

// DeleteApplication takes an application out of its job. It can be restored for DeleteKeep, then the retention task
// erases it with everything that belongs to it. People who manage every job may delete; whoever copied an application
// may take the copy back within UndoWindow.
func (s *Service) DeleteApplication(ctx context.Context, c Caller, jobID, appID string) error {
	cs, err := s.candidates()
	if err != nil {
		return err
	}
	a, err := s.access(ctx, c, jobID)
	if err != nil {
		return err
	}
	if !formschema.IsUUID(appID) {
		return ErrNotFound
	}
	st, err := cs.CandidateState(ctx, c.OrgID, jobID, appID)
	if err != nil {
		return err
	}
	now := s.now()
	ownCopy := canDecide(c, a) && st.CopiedBy == c.UserID && st.CopiedAt != nil && now.Sub(*st.CopiedAt) <= UndoWindow
	if !canDelete(c, a) && !ownCopy {
		return forbidden("only somebody who manages every job can delete a candidate")
	}
	if st.LiveOffer {
		return ErrOfferLive
	}
	return cs.TrashApplication(ctx, c.OrgID, TrashChange{JobID: jobID, AppID: appID, ActorID: c.UserID, Now: now})
}

// RestoreApplication puts back a deleted application, as it was, within DeleteKeep of the delete. Whoever may delete
// candidates may, and whoever deleted this one.
func (s *Service) RestoreApplication(ctx context.Context, c Caller, jobID, appID string) error {
	cs, err := s.candidates()
	if err != nil {
		return err
	}
	a, err := s.access(ctx, c, jobID)
	if err != nil {
		return err
	}
	if !formschema.IsUUID(appID) {
		return ErrNotFound
	}
	if !canDelete(c, a) && !canDecide(c, a) {
		return forbidden("you cannot restore this candidate")
	}
	// Without the right to delete, only their own delete: the store checks who made it.
	return cs.RestoreApplication(ctx, c.OrgID, TrashChange{JobID: jobID, AppID: appID, ActorID: c.UserID, Now: s.now(),
		OnlyOwn: !canDelete(c, a)})
}

// twoJobs checks the application's job can be seen and the other job decided on, published or paused.
func (s *Service) twoJobs(ctx context.Context, c Caller, jobID, appID, toJobID string) (CandidateStore, *JobAccess, *JobAccess, error) {
	cs, err := s.candidates()
	if err != nil {
		return nil, nil, nil, err
	}
	from, err := s.access(ctx, c, jobID)
	if err != nil {
		return nil, nil, nil, err
	}
	if !formschema.IsUUID(appID) {
		return nil, nil, nil, ErrNotFound
	}
	toJobID = strings.TrimSpace(toJobID)
	if !formschema.IsUUID(toJobID) {
		return nil, nil, nil, invalid("job_id", "choose a job")
	}
	if toJobID == jobID {
		return nil, nil, nil, invalid("job_id", "they are already in this job")
	}
	to, err := s.access(ctx, c, toJobID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil, invalid("job_id", "choose a job")
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if !canDecide(c, to) {
		return nil, nil, nil, forbidden("you cannot add candidates to that job")
	}
	if to.Status != formschema.StatusPublished && to.Status != formschema.StatusPaused {
		return nil, nil, nil, ErrJobNotOpen
	}
	return cs, from, to, nil
}

// movable refuses what stays in its job: withdrawn and hired candidates, a flagged one before its review, and one
// with an offer still out.
func movable(st *CandidateState) error {
	switch {
	case st.Status == StatusWithdrawn || st.Status == StatusHired:
		return ErrInvalidTransition
	case st.Status == StatusFlagged:
		return ErrReviewRequired
	case st.LiveOffer:
		return ErrOfferLive
	}
	return nil
}

func validEmail(s string) bool {
	addr, err := mail.ParseAddress(s)
	return err == nil && addr.Address == s && strings.Contains(s[strings.LastIndex(s, "@"):], ".") && len(s) <= 254
}

func validE164(s string) bool {
	if len(s) < 8 || len(s) > 16 || s[0] != '+' || s[1] < '1' || s[1] > '9' {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
