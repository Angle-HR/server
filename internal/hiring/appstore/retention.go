package appstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Angle-HR/server/internal/hiring/appjobs"
	"github.com/Angle-HR/server/internal/hiring/outbox"
	"github.com/Angle-HR/server/internal/hiring/retention"
)

// ---- retention (phase 3d) ----

// An application nobody decided keeps its provisional date (set when it arrived) until its job closes; then the
// clock is the job's close date (or closing date plus a day) plus the job's retention months. The JobSource says
// which jobs have closed and when each clock ends ($2 job ids, $3 dates). LEAST makes sure a date is only ever
// pulled back, never pushed out.
const shortenRetentionSQL = `
UPDATE hiring.applications a
SET retention_until = LEAST(a.retention_until, base.until)
FROM unnest($2::uuid[], $3::timestamptz[]) AS base(id, until)
WHERE a.job_id = base.id AND a.tenant_id = $1::uuid
  AND a.status IN ('received', 'flagged', 'in_review') AND a.retention_until > base.until`

// Everything that belongs to an application follows its date.
const followRetentionSQL = `
WITH f AS (UPDATE hiring.application_files c SET retention_until = a.retention_until FROM hiring.applications a
           WHERE c.application_id = a.id AND c.tenant_id = $1::uuid AND c.retention_until > a.retention_until RETURNING 1),
     s AS (UPDATE hiring_restricted.special_answers c SET retention_until = a.retention_until FROM hiring.applications a
           WHERE c.application_id = a.id AND c.tenant_id = $1::uuid AND c.retention_until > a.retention_until RETURNING 1),
     r AS (UPDATE hiring.review_tasks c SET retention_until = a.retention_until FROM hiring.applications a
           WHERE c.application_id = a.id AND c.tenant_id = $1::uuid AND c.retention_until > a.retention_until RETURNING 1)
SELECT (SELECT count(*) FROM f) + (SELECT count(*) FROM s) + (SELECT count(*) FROM r)`

// ShortenForClosedJobs implements retention.Store. It returns the number of applications changed.
func (s *Store) ShortenForClosedJobs(ctx context.Context, tenantID string, closed []appjobs.ClosedJob) (int, error) {
	n := 0
	ids := make([]string, len(closed))
	until := make([]time.Time, len(closed))
	for i, c := range closed {
		ids[i], until[i] = c.JobID, c.Until
	}
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, shortenRetentionSQL, tenantID, ids, until)
		if err != nil {
			return fmt.Errorf("appstore: shorten retention: %w", err)
		}
		n = int(tag.RowsAffected())
		if n == 0 {
			return nil
		}
		var moved int
		if err = tx.QueryRow(ctx, followRetentionSQL, tenantID).Scan(&moved); err != nil {
			return fmt.Errorf("appstore: shorten retention of attached rows: %w", err)
		}
		return nil
	})
	return n, err
}

const dueApplicationsSQL = `
SELECT a.id::text, a.job_id::text,
       COALESCE((SELECT array_agg(f.id::text ORDER BY f.id) FROM hiring.application_files f
                 WHERE f.application_id = a.id AND f.tenant_id = a.tenant_id), '{}')::text[],
       COALESCE((SELECT array_agg(f.job_id::text ORDER BY f.id) FROM hiring.application_files f
                 WHERE f.application_id = a.id AND f.tenant_id = a.tenant_id), '{}')::text[],
       a.deleted_at IS NOT NULL,
       (COALESCE((SELECT array_agg(o.pdf_key ORDER BY o.id) FROM hiring.app_offers o
                  WHERE o.application_id = a.id AND o.tenant_id = a.tenant_id AND o.pdf_key <> ''), '{}')
        || COALESCE((SELECT array_agg(t.object_key ORDER BY t.id) FROM hiring.app_message_attachments t
                  WHERE t.application_id = a.id AND t.tenant_id = a.tenant_id), '{}')
        || COALESCE((SELECT array_agg(c.object_key ORDER BY c.id) FROM hiring.app_offer_files c
                  WHERE c.application_id = a.id AND c.tenant_id = a.tenant_id), '{}')
        -- The PDF of a contract, made when it is downloaded. Deleting one that was never made is fine.
        || COALESCE((SELECT array_agg('offers/' || p.tenant_id || '/' || p.id || '/contract.pdf' ORDER BY p.id) FROM hiring.app_offers p
                  WHERE p.application_id = a.id AND p.tenant_id = a.tenant_id), '{}'))::text[]
FROM hiring.applications a
WHERE a.tenant_id = $1::uuid AND a.retention_until < $2
ORDER BY a.retention_until, a.id
LIMIT $3`

// DueApplications implements retention.Store.
func (s *Store) DueApplications(ctx context.Context, tenantID string, now time.Time, limit int) ([]retention.Due, error) {
	var out []retention.Due
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, dueApplicationsSQL, tenantID, now, limit)
		if err != nil {
			return fmt.Errorf("appstore: list due applications: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var d retention.Due
			if err = rows.Scan(&d.ID, &d.JobID, &d.FileIDs, &d.FileJobIDs, &d.Deleted, &d.Keys); err != nil {
				return fmt.Errorf("appstore: scan due application: %w", err)
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// The row is locked and checked again, so an application whose date was moved after it was listed is left alone.
const lockDueApplicationSQL = `
SELECT 1 FROM hiring.applications WHERE id = $1::uuid AND tenant_id = $2::uuid AND retention_until < $3 FOR UPDATE`

const deleteApplicationFilesSQL = `DELETE FROM hiring.application_files WHERE application_id = $1::uuid AND tenant_id = $2::uuid`

// The special category answers, review task and unsent emails go with the application (ON DELETE CASCADE).
const deleteApplicationSQL = `DELETE FROM hiring.applications WHERE id = $1::uuid AND tenant_id = $2::uuid`

// DeleteApplication implements retention.Store.
func (s *Store) DeleteApplication(ctx context.Context, tenantID string, d retention.Due, now time.Time) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, lockDueApplicationSQL, d.ID, tenantID, now).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // already deleted, or no longer due
		}
		if err != nil {
			return fmt.Errorf("appstore: lock application: %w", err)
		}
		if _, err = tx.Exec(ctx, deleteApplicationFilesSQL, d.ID, tenantID); err != nil {
			return fmt.Errorf("appstore: delete application files: %w", err)
		}
		event := "application_deleted: retention period ended (application " + d.ID + ")"
		if d.Deleted {
			event = "application_deleted: deleted by the hiring team 30 days ago (application " + d.ID + ")"
		}
		if _, err = tx.Exec(ctx, complianceDeletionSQL, d.JobID, tenantID, event); err != nil {
			return fmt.Errorf("appstore: log deletion: %w", err)
		}
		if _, err = tx.Exec(ctx, deleteApplicationSQL, d.ID, tenantID); err != nil {
			return fmt.Errorf("appstore: delete application: %w", err)
		}
		return nil
	})
}

const deleteExpiredBlocksSQL = `DELETE FROM hiring.reapply_blocks WHERE tenant_id = $1::uuid AND retention_until < $2`

// DeleteExpiredBlocks implements retention.Store.
func (s *Store) DeleteExpiredBlocks(ctx context.Context, tenantID string, now time.Time) (int, error) {
	n := 0
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, deleteExpiredBlocksSQL, tenantID, now)
		if err != nil {
			return fmt.Errorf("appstore: delete expired reapply blocks: %w", err)
		}
		n = int(tag.RowsAffected())
		return nil
	})
	return n, err
}

const deleteOldEmailsSQL = `DELETE FROM hiring.email_outbox WHERE tenant_id = $1::uuid AND retention_until < $2`

// DeleteOldEmails implements retention.Store.
func (s *Store) DeleteOldEmails(ctx context.Context, tenantID string, now time.Time) (int, error) {
	n := 0
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, deleteOldEmailsSQL, tenantID, now)
		if err != nil {
			return fmt.Errorf("appstore: delete old emails: %w", err)
		}
		n = int(tag.RowsAffected())
		return nil
	})
	return n, err
}

const noticePurpose = "Telling the company which applications were deleted"

const insertNoticeSQL = `
INSERT INTO hiring.email_outbox (tenant_id, kind, recipient, data, retention_until, lawful_basis, collection_purpose)
VALUES ($1::uuid, 'retention_notice', $2, $3::jsonb, $4, 'legitimate_interests', $5)`

// QueueNotice implements retention.Store.
func (s *Store) QueueNotice(ctx context.Context, tenantID string, now time.Time, to, company string, items []retention.NoticeItem) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		data, err := json.Marshal(map[string]any{"company": company, "items": items})
		if err != nil {
			return fmt.Errorf("appstore: encode notice: %w", err)
		}
		if _, err = tx.Exec(ctx, insertNoticeSQL, tenantID, to, data, now.Add(OutboxRetention), noticePurpose); err != nil {
			return fmt.Errorf("appstore: queue notice: %w", err)
		}
		return nil
	})
}

// ---- email outbox (phase 3d) ----

// SKIP LOCKED lets two runs share the work; the lease moves next_attempt_at forward, so a crash between sending
// and marking only repeats the email after the lease, never at once.
const leaseEmailsSQL = `
UPDATE hiring.email_outbox o
SET attempts = o.attempts + 1, next_attempt_at = $2::timestamptz + make_interval(secs => $4::float8)
WHERE o.id IN (
    SELECT id FROM hiring.email_outbox
    WHERE tenant_id = $1::uuid AND status = 'pending' AND next_attempt_at <= $2
      -- An email about a deleted candidate waits: they may be restored, or it is erased with them.
      AND NOT EXISTS (SELECT 1 FROM hiring.applications a
                      WHERE a.id = email_outbox.application_id AND a.deleted_at IS NOT NULL)
    ORDER BY next_attempt_at, id
    LIMIT $3
    FOR UPDATE SKIP LOCKED)
RETURNING o.id::text, o.kind, o.recipient, o.recipient_name, o.data, o.attempts`

// Lease implements outbox.Store.
func (s *Store) Lease(ctx context.Context, tenantID string, now time.Time, limit int, lease time.Duration) ([]outbox.Email, error) {
	var out []outbox.Email
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, leaseEmailsSQL, tenantID, now, limit, lease.Seconds())
		if err != nil {
			return fmt.Errorf("appstore: lease emails: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var e outbox.Email
			var data []byte
			if err = rows.Scan(&e.ID, &e.Kind, &e.Recipient, &e.Name, &data, &e.Attempts); err != nil {
				return fmt.Errorf("appstore: scan email: %w", err)
			}
			e.Data = json.RawMessage(data)
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

const markEmailSentSQL = `
UPDATE hiring.email_outbox SET status = 'sent', sent_at = $3, last_error = ''
WHERE id = $1::uuid AND tenant_id = $2::uuid`

// MarkSent implements outbox.Store.
func (s *Store) MarkSent(ctx context.Context, tenantID, id string, now time.Time) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, markEmailSentSQL, id, tenantID, now); err != nil {
			return fmt.Errorf("appstore: mark email sent: %w", err)
		}
		return nil
	})
}

const markEmailFailedSQL = `
UPDATE hiring.email_outbox
SET last_error = $3, status = CASE WHEN $4::boolean THEN 'failed' ELSE status END, next_attempt_at = $5
WHERE id = $1::uuid AND tenant_id = $2::uuid`

// MarkFailed implements outbox.Store.
func (s *Store) MarkFailed(ctx context.Context, tenantID, id, reason string, final bool, next time.Time) error {
	return s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, markEmailFailedSQL, id, tenantID, reason, final, next); err != nil {
			return fmt.Errorf("appstore: mark email failed: %w", err)
		}
		return nil
	})
}
