package appstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

// ---- editing a candidate, moving or copying them to another job, deleting them ----

var _ applications.CandidateStore = (*Store)(nil)

// liveOfferSQL is true while the application $1 has an offer that is a draft or out with the candidate. The service
// checks it first for a clear answer; the store checks it again under the row lock.
const liveOfferSQL = `EXISTS (SELECT 1 FROM hiring.app_offers o WHERE o.application_id = $1::uuid AND o.tenant_id = $3::uuid
       AND o.status IN ('draft', 'sent', 'viewed'))`

const candidateStateSQL = `
SELECT a.status, a.candidate_email, a.form_id::text, a.form_version,
       EXISTS (SELECT 1 FROM hiring.app_offers o WHERE o.application_id = a.id AND o.tenant_id = a.tenant_id
               AND o.status IN ('draft', 'sent', 'viewed')),
       COALESCE(a.copied_by::text, ''), a.copied_at, COALESCE(a.deleted_by::text, ''),
       m.from_job_id::text, COALESCE(m.moved_by::text, ''), m.moved_at
FROM hiring.applications a
LEFT JOIN hiring.app_job_moves m ON m.application_id = a.id AND m.tenant_id = a.tenant_id AND m.to_job_id = a.job_id
WHERE a.id = $1::uuid AND a.job_id = $2::uuid AND a.tenant_id = $3::uuid AND a.deleted_at IS NULL`

// CandidateState implements applications.CandidateStore.
func (s *Store) CandidateState(ctx context.Context, tenantID, jobID, appID string) (*applications.CandidateState, error) {
	var st applications.CandidateState
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var (
			fromJob *string
			movedBy string
			movedAt *time.Time
		)
		err := tx.QueryRow(ctx, candidateStateSQL, appID, jobID, tenantID).Scan(&st.Status, &st.Email, &st.FormID,
			&st.FormVersion, &st.LiveOffer, &st.CopiedBy, &st.CopiedAt, &st.DeletedBy, &fromJob, &movedBy, &movedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: candidate state: %w", err)
		}
		if fromJob != nil && movedAt != nil {
			st.Move = &applications.Move{FromJobID: *fromJob, MovedBy: movedBy, MovedAt: *movedAt}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// ---- edit ----

const lockCandidateSQL = `
SELECT candidate_name, candidate_email, answers
FROM hiring.applications WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid AND deleted_at IS NULL
FOR UPDATE`

const editCandidateSQL = `
UPDATE hiring.applications SET candidate_name = $4, candidate_email = $5, answers = $6::jsonb
WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid`

// EditCandidate implements applications.CandidateStore. The details live in the application's own columns and in its
// answers (the form's name, email and phone questions); both change, so what the team reads stays the same.
func (s *Store) EditCandidate(ctx context.Context, tenantID string, in applications.EditChange) ([]applications.FieldChange, error) {
	changes := []applications.FieldChange{}
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var (
			name, email string
			raw         []byte
		)
		err := tx.QueryRow(ctx, lockCandidateSQL, in.AppID, in.JobID, tenantID).Scan(&name, &email, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: lock candidate: %w", err)
		}
		answers := map[string]json.RawMessage{}
		if err = json.Unmarshal(raw, &answers); err != nil {
			return fmt.Errorf("appstore: decode answers: %w", err)
		}
		phone := ""
		if in.PhoneQuestion != "" {
			_ = json.Unmarshal(answers[in.PhoneQuestion], &phone)
		}
		set := func(question, value string) {
			if question == "" {
				return
			}
			if value == "" {
				delete(answers, question)
				return
			}
			answers[question], _ = json.Marshal(value)
		}
		for _, c := range []applications.FieldChange{
			{Field: "name", From: name, To: in.Fields.Name},
			{Field: "email", From: email, To: in.Fields.Email},
			{Field: "phone", From: phone, To: in.Fields.Phone},
		} {
			if c.From != c.To {
				changes = append(changes, c)
			}
		}
		if len(changes) == 0 {
			return nil
		}
		set(in.NameQuestion, in.Fields.Name)
		set(in.EmailQuestion, in.Fields.Email)
		set(in.PhoneQuestion, in.Fields.Phone)
		out, err := json.Marshal(answers)
		if err != nil {
			return fmt.Errorf("appstore: encode answers: %w", err)
		}
		if _, err = tx.Exec(ctx, editCandidateSQL, in.AppID, in.JobID, tenantID, in.Fields.Name, in.Fields.Email, out); err != nil {
			if mapPgError(err) == ErrConflict {
				return applications.ErrEmailTaken
			}
			return fmt.Errorf("appstore: edit candidate: %w", err)
		}
		// The timeline shows old and new values to the team; the audit log keeps which fields only.
		if err = insertEvent(ctx, tx, tenantID, in.JobID, in.AppID, in.ActorID, applications.EventCandidateEdited,
			map[string]any{"changes": changes}); err != nil {
			return err
		}
		fields := make([]string, len(changes))
		for i, c := range changes {
			fields[i] = c.Field
		}
		return audit(ctx, tx, tenantID, in.JobID, in.ActorID, "application.edited",
			map[string]any{"application_id": in.AppID, "fields": fields})
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// ---- moving to another job ----

const lockForMoveSQL = `
SELECT status, COALESCE(stage_id::text, ''), status_note, disqualify_reason, decided_at, COALESCE(decided_by::text, ''),
       retention_until, retention_before_decision, first_opened_at IS NOT NULL, ` + liveOfferSQL + `
FROM hiring.applications WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid AND deleted_at IS NULL
FOR UPDATE`

// The job_id kept beside an application in these tables follows it. application_files keeps the job a file was
// uploaded to: it is part of where the file is stored.
var followJobTables = []string{"app_events", "app_messages", "app_interviews", "app_offers", "app_message_attachments", "review_tasks"}

const placeInJobSQL = `
UPDATE hiring.applications SET job_id = $4::uuid, stage_id = $5::uuid, status = $6, status_note = $7,
    disqualify_reason = $8, decided_at = $9, decided_by = NULLIF($10, '')::uuid, retention_until = $11,
    retention_before_decision = $12
WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid`

const countOutSQL = `
UPDATE hiring.job_applicant_counts SET applicant_count = GREATEST(applicant_count - 1, 0),
    new_applicant_count = GREATEST(new_applicant_count - CASE WHEN $3::boolean THEN 0 ELSE 1 END, 0)
WHERE job_id = $1::uuid AND tenant_id = $2::uuid`

const countInSQL = `
INSERT INTO hiring.job_applicant_counts (job_id, tenant_id, applicant_count, new_applicant_count)
VALUES ($1::uuid, $2::uuid, 1, CASE WHEN $3::boolean THEN 0 ELSE 1 END)
ON CONFLICT (job_id) DO UPDATE SET
    applicant_count = hiring.job_applicant_counts.applicant_count + 1,
    new_applicant_count = hiring.job_applicant_counts.new_applicant_count + EXCLUDED.new_applicant_count`

const saveMoveSQL = `
INSERT INTO hiring.app_job_moves (application_id, tenant_id, from_job_id, to_job_id, from_stage_id, from_status,
    from_status_note, from_reason, from_decided_at, from_decided_by, from_retention, from_retention_before_decision,
    from_block_until, moved_by, moved_at)
VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, NULLIF($5, '')::uuid, $6, $7, $8, $9, NULLIF($10, '')::uuid, $11, $12, $13,
        $14::uuid, $15)
ON CONFLICT (application_id) DO UPDATE SET from_job_id = EXCLUDED.from_job_id, to_job_id = EXCLUDED.to_job_id,
    from_stage_id = EXCLUDED.from_stage_id, from_status = EXCLUDED.from_status,
    from_status_note = EXCLUDED.from_status_note, from_reason = EXCLUDED.from_reason,
    from_decided_at = EXCLUDED.from_decided_at, from_decided_by = EXCLUDED.from_decided_by,
    from_retention = EXCLUDED.from_retention, from_retention_before_decision = EXCLUDED.from_retention_before_decision,
    from_block_until = EXCLUDED.from_block_until, moved_by = EXCLUDED.moved_by, moved_at = EXCLUDED.moved_at`

const blockUntilSQL = `SELECT blocked_until FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid AND email_hmac = $2`

// placed is where and how an application is in a job.
type placed struct {
	status, stageID         string
	note, reason            *string
	decidedAt               *time.Time
	decidedBy               string
	retention               time.Time
	retentionBeforeDecision *time.Time
	opened                  bool
}

// relocate puts the application in toJob as p says and moves everything kept beside it, with the counters.
func relocate(ctx context.Context, tx pgx.Tx, tenantID, appID, fromJob, toJob string, p placed) error {
	if _, err := tx.Exec(ctx, placeInJobSQL, appID, fromJob, tenantID, toJob, p.stageID, p.status, p.note, p.reason,
		p.decidedAt, p.decidedBy, p.retention, p.retentionBeforeDecision); err != nil {
		if mapPgError(err) == ErrConflict {
			return applications.ErrAlreadyApplied
		}
		return fmt.Errorf("appstore: move application: %w", err)
	}
	for _, t := range followJobTables {
		if _, err := tx.Exec(ctx, `UPDATE hiring.`+t+` SET job_id = $3::uuid WHERE application_id = $1::uuid AND tenant_id = $2::uuid`,
			appID, tenantID, toJob); err != nil {
			return fmt.Errorf("appstore: move %s: %w", t, err)
		}
	}
	if _, err := tx.Exec(ctx, countOutSQL, fromJob, tenantID, p.opened); err != nil {
		return fmt.Errorf("appstore: count out: %w", err)
	}
	if _, err := tx.Exec(ctx, countInSQL, toJob, tenantID, p.opened); err != nil {
		return fmt.Errorf("appstore: count in: %w", err)
	}
	return nil
}

// ChangeJob implements applications.CandidateStore. A disqualified candidate is reopened in the other job, as a stage
// move out of Disqualified would: the decision goes, the reapply block is lifted and a rejection email still waiting is
// stopped. What they had is kept for Undo.
// Special category answers the new job does not declare are erased, and Undo does not bring them back.
func (s *Store) ChangeJob(ctx context.Context, tenantID string, in applications.JobChange) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var (
			was  placed
			live bool
		)
		err := tx.QueryRow(ctx, lockForMoveSQL, in.AppID, in.FromJobID, tenantID).Scan(&was.status, &was.stageID,
			&was.note, &was.reason, &was.decidedAt, &was.decidedBy, &was.retention, &was.retentionBeforeDecision, &was.opened, &live)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: lock application: %w", err)
		}
		switch was.status {
		case applications.StatusWithdrawn, applications.StatusHired:
			return applications.ErrInvalidTransition
		case applications.StatusFlagged:
			return applications.ErrReviewRequired
		}
		if live {
			return applications.ErrOfferLive
		}
		if err = ensureStages(ctx, tx, tenantID, in.ToJobID); err != nil {
			return err
		}
		applied, err := stageIDByKind(ctx, tx, tenantID, in.ToJobID, applications.KindApplied)
		if err != nil {
			return err
		}
		now := placed{status: was.status, stageID: applied, retention: was.retention, opened: was.opened}
		var blockUntil *time.Time
		if was.status == applications.StatusRejected {
			now.status = applications.StatusReceived
			if was.retentionBeforeDecision != nil {
				now.retention = *was.retentionBeforeDecision
			}
			if in.EmailHMAC != "" {
				err = tx.QueryRow(ctx, blockUntilSQL, tenantID, in.EmailHMAC).Scan(&blockUntil)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("appstore: reapply block: %w", err)
				}
			}
		}
		if err = relocate(ctx, tx, tenantID, in.AppID, in.FromJobID, in.ToJobID, now); err != nil {
			return err
		}
		if err = eraseUndeclaredSpecial(ctx, tx, tenantID, in); err != nil {
			return err
		}
		if was.status == applications.StatusRejected {
			if err = reopenTx(ctx, tx, tenantID, &applications.Change{AppID: in.AppID, JobID: in.ToJobID, ActorID: in.ActorID,
				Reopen: &applications.Reopen{EmailHMAC: in.EmailHMAC}}); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, saveMoveSQL, in.AppID, tenantID, in.FromJobID, in.ToJobID, was.stageID, was.status, was.note,
			was.reason, was.decidedAt, was.decidedBy, was.retention, was.retentionBeforeDecision, blockUntil, in.ActorID, in.Now); err != nil {
			return fmt.Errorf("appstore: keep move: %w", err)
		}
		data := map[string]any{"from_job_id": in.FromJobID, "to_job_id": in.ToJobID, "from_job": in.FromJob, "to_job": in.ToJob}
		if err = insertEvent(ctx, tx, tenantID, in.ToJobID, in.AppID, in.ActorID, applications.EventJobChanged, data); err != nil {
			return err
		}
		return auditMove(ctx, tx, tenantID, in.AppID, in.FromJobID, in.ToJobID, in.ActorID, false)
	})
}

const lockMoveSQL = `
SELECT from_job_id::text, COALESCE(from_stage_id::text, ''), from_status, from_status_note, from_reason, from_decided_at,
       COALESCE(from_decided_by::text, ''), from_retention, from_retention_before_decision, from_block_until
FROM hiring.app_job_moves
WHERE application_id = $1::uuid AND tenant_id = $2::uuid AND to_job_id = $3::uuid AND moved_at = $4
FOR UPDATE`

const openedSQL = `
SELECT first_opened_at IS NOT NULL, ` + liveOfferSQL + ` FROM hiring.applications
WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid AND deleted_at IS NULL FOR UPDATE`

// UndoJobChange implements applications.CandidateStore: the application goes back to the job, stage and status it
// had, with its decision, its deletion date and its reapply block. Emails a move stopped stay stopped.
func (s *Store) UndoJobChange(ctx context.Context, tenantID string, in applications.UndoJob) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var (
			was        placed
			fromJob    string
			blockUntil *time.Time
		)
		err := tx.QueryRow(ctx, lockMoveSQL, in.AppID, tenantID, in.JobID, in.MovedAt).Scan(&fromJob, &was.stageID,
			&was.status, &was.note, &was.reason, &was.decidedAt, &was.decidedBy, &was.retention, &was.retentionBeforeDecision, &blockUntil)
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.ErrNothingToUndo
		}
		if err != nil {
			return fmt.Errorf("appstore: load move: %w", err)
		}
		var live bool
		if err = tx.QueryRow(ctx, openedSQL, in.AppID, in.JobID, tenantID).Scan(&was.opened, &live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return applications.ErrNothingToUndo
			}
			return fmt.Errorf("appstore: lock application: %w", err)
		}
		if live {
			return applications.ErrOfferLive
		}
		// The stage it was in may have been deleted since: then it goes to Applied.
		if err = ensureStages(ctx, tx, tenantID, fromJob); err != nil {
			return err
		}
		var ok bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM hiring.app_job_stages WHERE id = NULLIF($1, '')::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid)`,
			was.stageID, fromJob, tenantID).Scan(&ok); err != nil {
			return fmt.Errorf("appstore: stage: %w", err)
		}
		if !ok {
			if was.stageID, err = stageIDByKind(ctx, tx, tenantID, fromJob, applications.KindApplied); err != nil {
				return err
			}
		}
		if err = relocate(ctx, tx, tenantID, in.AppID, in.JobID, fromJob, was); err != nil {
			return err
		}
		if was.status == applications.StatusRejected {
			var moved int
			if err = tx.QueryRow(ctx, followOneRetentionSQL, in.AppID, tenantID).Scan(&moved); err != nil {
				return fmt.Errorf("appstore: follow retention: %w", err)
			}
			if blockUntil != nil && in.EmailHMAC != "" {
				if _, err = tx.Exec(ctx, upsertBlockSQL, tenantID, in.EmailHMAC, *blockUntil); err != nil {
					return fmt.Errorf("appstore: reapply block: %w", err)
				}
			}
		}
		if _, err = tx.Exec(ctx, `DELETE FROM hiring.app_job_moves WHERE application_id = $1::uuid AND tenant_id = $2::uuid`,
			in.AppID, tenantID); err != nil {
			return fmt.Errorf("appstore: drop move: %w", err)
		}
		data := map[string]any{"from_job_id": in.JobID, "to_job_id": fromJob, "from_job": in.ToJob, "to_job": in.FromJob, "undo": true}
		if err = insertEvent(ctx, tx, tenantID, fromJob, in.AppID, in.ActorID, applications.EventJobChanged, data); err != nil {
			return err
		}
		return auditMove(ctx, tx, tenantID, in.AppID, in.JobID, fromJob, in.ActorID, true)
	})
}

// auditMove writes the move to the audit log of both jobs.
func auditMove(ctx context.Context, tx pgx.Tx, tenantID, appID, fromJob, toJob, actorID string, undo bool) error {
	if err := audit(ctx, tx, tenantID, fromJob, actorID, "application.moved_out",
		map[string]any{"application_id": appID, "to_job_id": toJob, "undo": undo}); err != nil {
		return err
	}
	return audit(ctx, tx, tenantID, toJob, actorID, "application.moved_in",
		map[string]any{"application_id": appID, "from_job_id": fromJob, "undo": undo})
}

func audit(ctx context.Context, tx pgx.Tx, tenantID, jobID, actorID, action string, diff map[string]any) error {
	raw, err := json.Marshal(diff)
	if err != nil {
		return fmt.Errorf("appstore: encode audit: %w", err)
	}
	if _, err = tx.Exec(ctx, insertAuditSQL, jobID, tenantID, actorID, action, raw); err != nil {
		return fmt.Errorf("appstore: audit %s: %w", action, err)
	}
	return nil
}

// ---- copying to another job ----

const copyFilesSQL = `
SELECT f.id::text, f.job_id::text, f.content_type, COALESCE(f.size_bytes, -1)
FROM hiring.application_files f JOIN hiring.applications a ON a.id = f.application_id AND a.tenant_id = f.tenant_id
WHERE f.application_id = $1::uuid AND a.job_id = $2::uuid AND f.tenant_id = $3::uuid AND f.status = 'claimed'
  AND a.deleted_at IS NULL
ORDER BY f.created_at, f.id`

const alreadyInSQL = `
SELECT EXISTS (SELECT 1 FROM hiring.applications a JOIN hiring.applications o
                 ON o.tenant_id = a.tenant_id AND o.job_id = $3::uuid AND lower(o.candidate_email) = lower(a.candidate_email)
                AND o.deleted_at IS NULL
               WHERE a.id = $1::uuid AND a.tenant_id = $2::uuid)`

// CopyFiles implements applications.CandidateStore.
func (s *Store) CopyFiles(ctx context.Context, tenantID, fromJobID, appID, toJobID string) ([]applications.CopyFile, error) {
	var out []applications.CopyFile
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, appOnJobSQL, appID, fromJobID, tenantID).Scan(&one); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("appstore: application: %w", err)
		}
		var taken bool
		if err := tx.QueryRow(ctx, alreadyInSQL, appID, tenantID, toJobID).Scan(&taken); err != nil {
			return fmt.Errorf("appstore: already applied: %w", err)
		}
		if taken {
			return applications.ErrAlreadyApplied
		}
		rows, err := tx.Query(ctx, copyFilesSQL, appID, fromJobID, tenantID)
		if err != nil {
			return fmt.Errorf("appstore: files to copy: %w", err)
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (applications.CopyFile, error) {
			var f applications.CopyFile
			err := r.Scan(&f.ID, &f.JobID, &f.ContentType, &f.Size)
			return f, err
		})
		return err
	})
	return out, err
}

// The copy is what the candidate sent: their details, answers and consent, with the application's first deletion date.
// Special category answers stay with the original: the other job did not ask for them. It is in Applied, unopened.
const insertCopySQL = `
INSERT INTO hiring.applications
    (id, tenant_id, job_id, form_id, form_version, candidate_name, candidate_email, candidate_country, candidate_market,
     answers, status, flags, source, notice_version, notice_acknowledged_at, consent_given_at, submitted_at,
     retention_until, lawful_basis, collection_purpose, allowed_downstream_purposes, stage_id, copied_from, copied_by,
     copied_at)
SELECT $4::uuid, a.tenant_id, $3::uuid, a.form_id, a.form_version, a.candidate_name, a.candidate_email, a.candidate_country,
       a.candidate_market, a.answers, 'received', '[]'::jsonb, a.source, a.notice_version, a.notice_acknowledged_at,
       a.consent_given_at, a.submitted_at, COALESCE(a.retention_before_decision, a.retention_until), a.lawful_basis,
       a.collection_purpose, a.allowed_downstream_purposes, $5::uuid, a.id, $6::uuid, $7
FROM hiring.applications a
WHERE a.id = $1::uuid AND a.job_id = $2::uuid AND a.tenant_id = $8::uuid AND a.deleted_at IS NULL`

const insertCopyFileSQL = `
INSERT INTO hiring.application_files
    (id, tenant_id, job_id, question_id, application_id, original_filename, content_type, declared_size_bytes, size_bytes,
     sha256, status, retention_until, lawful_basis, collection_purpose, allowed_downstream_purposes)
SELECT $1::uuid, f.tenant_id, $3::uuid, f.question_id, $4::uuid, f.original_filename, f.content_type, f.declared_size_bytes,
       f.size_bytes, f.sha256, 'claimed', a.retention_until, f.lawful_basis, f.collection_purpose, f.allowed_downstream_purposes
FROM hiring.application_files f, hiring.applications a
WHERE f.id = $2::uuid AND f.tenant_id = $5::uuid AND a.id = $4::uuid`

// CopyApplication implements applications.CandidateStore.
func (s *Store) CopyApplication(ctx context.Context, tenantID string, in applications.CopyChange) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		if err := ensureStages(ctx, tx, tenantID, in.ToJobID); err != nil {
			return err
		}
		applied, err := stageIDByKind(ctx, tx, tenantID, in.ToJobID, applications.KindApplied)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, insertCopySQL, in.AppID, in.FromJobID, in.ToJobID, in.NewID, applied, in.ActorID, in.Now, tenantID)
		if err != nil {
			if mapPgError(err) == ErrConflict {
				return applications.ErrAlreadyApplied
			}
			return fmt.Errorf("appstore: copy application: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		for _, f := range in.Files {
			if _, err = tx.Exec(ctx, insertCopyFileSQL, f.NewID, f.ID, in.ToJobID, in.NewID, tenantID); err != nil {
				return fmt.Errorf("appstore: copy file: %w", err)
			}
		}
		if _, err = tx.Exec(ctx, countInSQL, in.ToJobID, tenantID, false); err != nil {
			return fmt.Errorf("appstore: count in: %w", err)
		}
		if err = insertEvent(ctx, tx, tenantID, in.ToJobID, in.NewID, in.ActorID, applications.EventCopiedIn, map[string]any{
			"from_job_id": in.FromJobID, "from_job": in.FromJob, "from_application_id": in.AppID,
		}); err != nil {
			return err
		}
		if err = insertEvent(ctx, tx, tenantID, in.FromJobID, in.AppID, in.ActorID, applications.EventCopiedOut, map[string]any{
			"to_job_id": in.ToJobID, "to_job": in.ToJob, "to_application_id": in.NewID,
		}); err != nil {
			return err
		}
		if err = audit(ctx, tx, tenantID, in.FromJobID, in.ActorID, "application.copied_out",
			map[string]any{"application_id": in.AppID, "to_job_id": in.ToJobID, "copy_id": in.NewID}); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, in.ToJobID, in.ActorID, "application.copied_in",
			map[string]any{"application_id": in.NewID, "from_job_id": in.FromJobID, "from_application_id": in.AppID})
	})
}

// ---- deleting and restoring ----

// The deletion date comes forward to DeleteKeep from now, never later than it was, and everything that belongs to the
// application follows. The one it had is kept for a restore.
const trashSQL = `
UPDATE hiring.applications SET deleted_at = $4, deleted_by = $5::uuid, retention_before_delete = retention_until,
    retention_until = LEAST(retention_until, $6::timestamptz)
WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid AND deleted_at IS NULL
RETURNING first_opened_at IS NOT NULL`

const lockForTrashSQL = `
SELECT ` + liveOfferSQL + ` FROM hiring.applications
WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid AND deleted_at IS NULL FOR UPDATE`

// TrashApplication implements applications.CandidateStore.
func (s *Store) TrashApplication(ctx context.Context, tenantID string, in applications.TrashChange) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var live bool
		err := tx.QueryRow(ctx, lockForTrashSQL, in.AppID, in.JobID, tenantID).Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: lock application: %w", err)
		}
		if live {
			return applications.ErrOfferLive
		}
		var opened bool
		err = tx.QueryRow(ctx, trashSQL, in.AppID, in.JobID, tenantID, in.Now, in.ActorID, in.Now.Add(applications.DeleteKeep)).Scan(&opened)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: delete application: %w", err)
		}
		var moved int
		if err = tx.QueryRow(ctx, followOneRetentionSQL, in.AppID, tenantID).Scan(&moved); err != nil {
			return fmt.Errorf("appstore: follow retention: %w", err)
		}
		if _, err = tx.Exec(ctx, countOutSQL, in.JobID, tenantID, opened); err != nil {
			return fmt.Errorf("appstore: count out: %w", err)
		}
		if err = insertEvent(ctx, tx, tenantID, in.JobID, in.AppID, in.ActorID, applications.EventDeleted, map[string]any{}); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, in.JobID, in.ActorID, "application.deleted", map[string]any{"application_id": in.AppID})
	})
}

const restoreSQL = `
UPDATE hiring.applications SET deleted_at = NULL, deleted_by = NULL,
    retention_until = COALESCE(retention_before_delete, retention_until), retention_before_delete = NULL
WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid AND deleted_at IS NOT NULL
  AND retention_until > $4 AND (NOT $5::boolean OR deleted_by = $6::uuid)
RETURNING first_opened_at IS NOT NULL`

// RestoreApplication implements applications.CandidateStore. One the retention task has erased is gone.
func (s *Store) RestoreApplication(ctx context.Context, tenantID string, in applications.TrashChange) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var opened bool
		err := tx.QueryRow(ctx, restoreSQL, in.AppID, in.JobID, tenantID, in.Now, in.OnlyOwn, in.ActorID).Scan(&opened)
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.ErrNotDeleted
		}
		if mapPgError(err) == ErrConflict {
			return applications.ErrAlreadyApplied
		}
		if err != nil {
			return fmt.Errorf("appstore: restore application: %w", err)
		}
		var moved int
		if err = tx.QueryRow(ctx, restoreRetentionSQL, in.AppID, tenantID).Scan(&moved); err != nil {
			return fmt.Errorf("appstore: restore retention: %w", err)
		}
		if _, err = tx.Exec(ctx, countInSQL, in.JobID, tenantID, opened); err != nil {
			return fmt.Errorf("appstore: count in: %w", err)
		}
		if err = insertEvent(ctx, tx, tenantID, in.JobID, in.AppID, in.ActorID, applications.EventRestored, map[string]any{}); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, in.JobID, in.ActorID, "application.restored", map[string]any{"application_id": in.AppID})
	})
}
