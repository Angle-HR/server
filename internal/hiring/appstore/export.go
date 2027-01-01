package appstore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

const exportApplicationsSQL = `
SELECT a.id::text, a.candidate_name, a.candidate_email, COALESCE(s.name, ''), a.candidate_country::text, a.submitted_at
FROM unnest($3::text[]) WITH ORDINALITY AS wanted(id, ord)
JOIN hiring.applications a ON a.id = wanted.id::uuid
LEFT JOIN hiring.app_job_stages s ON s.id = a.stage_id AND s.tenant_id = a.tenant_id
WHERE a.tenant_id = $1::uuid AND a.job_id = $2::uuid AND a.deleted_at IS NULL
ORDER BY wanted.ord`

// Export implements applications.Store. The audit entry holds the ids that went into the file, never the candidates'
// details, and is written in the same transaction as the read: when it cannot be written, there is no export.
func (s *Store) Export(ctx context.Context, tenantID string, in applications.ExportInput) ([]applications.ExportRow, error) {
	var out []applications.ExportRow
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, exportApplicationsSQL, tenantID, in.JobID, in.AppIDs)
		if err != nil {
			return fmt.Errorf("appstore: export applications: %w", err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var (
				id string
				a  applications.ExportRow
			)
			if err = rows.Scan(&id, &a.Name, &a.Email, &a.Stage, &a.Country, &a.SubmittedAt); err != nil {
				return fmt.Errorf("appstore: scan export: %w", err)
			}
			ids = append(ids, id)
			out = append(out, a)
		}
		if err = rows.Err(); err != nil {
			return fmt.Errorf("appstore: export applications: %w", err)
		}
		rows.Close()
		if len(ids) == 0 {
			return ErrNotFound
		}
		diff, err := json.Marshal(map[string]any{"application_ids": ids, "count": len(ids), "format": in.Format})
		if err != nil {
			return fmt.Errorf("appstore: audit export: %w", err)
		}
		if _, err = tx.Exec(ctx, insertAuditSQL, in.JobID, tenantID, in.ActorID, "application.exported", diff); err != nil {
			return fmt.Errorf("appstore: audit export: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
