package appstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

// The only reads of hiring_restricted.special_answers. What they return is still encrypted.
const specialAnswersSQL = `
SELECT s.application_id::text, a.form_id::text, a.form_version, s.question_id, s.category, s.legal_condition,
       s.collection_purpose, s.retention_until, s.key_id, s.nonce, s.ciphertext
FROM hiring_restricted.special_answers s
JOIN hiring.applications a ON a.id = s.application_id AND a.tenant_id = s.tenant_id
WHERE s.tenant_id = $1::uuid AND a.job_id = $2::uuid AND a.deleted_at IS NULL AND s.category = ANY($3::text[])`

const oneSpecialAnswersSQL = specialAnswersSQL + ` AND a.id = $4::uuid ORDER BY s.category, s.created_at, s.id`

// SpecialAnswers implements applications.SpecialStore. A read that finds no answer is recorded too.
func (s *Store) SpecialAnswers(ctx context.Context, tenantID string, in applications.SpecialRead) ([]applications.SealedAnswer, error) {
	var out []applications.SealedAnswer
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, appOnJobSQL, in.AppID, in.JobID, tenantID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: application of special category answers: %w", err)
		}
		if out, err = scanSpecial(ctx, tx, oneSpecialAnswersSQL, tenantID, in.JobID, in.Categories, in.AppID); err != nil {
			return err
		}
		if in.Adjustments {
			return auditSpecial(ctx, tx, tenantID, in.JobID, in.ActorID, "application.adjustments_viewed",
				map[string]any{"application_id": in.AppID})
		}
		return auditSpecial(ctx, tx, tenantID, in.JobID, in.ActorID, "application.special_answers_viewed",
			map[string]any{"application_id": in.AppID, "categories": in.Categories, "reason": in.Reason})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// JobSpecialAnswers implements applications.SpecialStore.
func (s *Store) JobSpecialAnswers(ctx context.Context, tenantID string, in applications.SpecialTotals) ([]applications.SealedAnswer, error) {
	var out []applications.SealedAnswer
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) (err error) {
		if out, err = scanSpecial(ctx, tx, specialAnswersSQL, tenantID, in.JobID, in.Categories); err != nil {
			return err
		}
		return auditSpecial(ctx, tx, tenantID, in.JobID, in.ActorID, "application.special_answers_summarized",
			map[string]any{"categories": in.Categories})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func scanSpecial(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]applications.SealedAnswer, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("appstore: read special category answers: %w", err)
	}
	defer rows.Close()
	var out []applications.SealedAnswer
	for rows.Next() {
		var a applications.SealedAnswer
		if err = rows.Scan(&a.AppID, &a.FormID, &a.FormVersion, &a.QuestionID, &a.Category, &a.LegalCondition, &a.Purpose,
			&a.RetentionUntil, &a.Sealed.KeyID, &a.Sealed.Nonce, &a.Sealed.Ciphertext); err != nil {
			return nil, fmt.Errorf("appstore: scan special category answer: %w", err)
		}
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("appstore: read special category answers: %w", err)
	}
	return out, nil
}

// An empty or missing list keeps nothing.
const eraseSpecialSQL = `
DELETE FROM hiring_restricted.special_answers
WHERE application_id = $1::uuid AND tenant_id = $2::uuid AND category <> ALL(COALESCE($3::text[], '{}'))
RETURNING category`

// eraseUndeclaredSpecial deletes the special category answers of a moved application that its new job does not
// declare: nothing allows holding them there. It is for good, a move taken back does not return them.
func eraseUndeclaredSpecial(ctx context.Context, tx pgx.Tx, tenantID string, in applications.JobChange) error {
	rows, err := tx.Query(ctx, eraseSpecialSQL, in.AppID, tenantID, in.DeclaredCategories)
	if err != nil {
		return fmt.Errorf("appstore: erase special category answers: %w", err)
	}
	erased, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("appstore: erase special category answers: %w", err)
	}
	if len(erased) == 0 {
		return nil
	}
	return auditSpecial(ctx, tx, tenantID, in.ToJobID, in.ActorID, "application.special_answers_erased",
		map[string]any{"application_id": in.AppID, "categories": erased, "from_job_id": in.FromJobID})
}

// auditSpecial records what was done with special category answers. diff never holds one.
func auditSpecial(ctx context.Context, tx pgx.Tx, tenantID, jobID, actorID, action string, diff map[string]any) error {
	raw, err := json.Marshal(diff)
	if err != nil {
		return fmt.Errorf("appstore: audit special category answers: %w", err)
	}
	if _, err = tx.Exec(ctx, insertAuditSQL, jobID, tenantID, actorID, action, raw); err != nil {
		return fmt.Errorf("appstore: audit special category answers: %w", err)
	}
	return nil
}
