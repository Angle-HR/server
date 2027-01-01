-- What the hiring team can change about a candidate, besides where they are in the pipeline: their name, email and
-- phone (no new columns: the application's own and its answers), the job they are in, a copy in another job, and
-- deleting them.
--
--   hiring.applications.deleted_at, deleted_by  a deleted application is hidden from the team at once and erased
--                               by the retention task 30 days later. Until then it can be restored.
--   hiring.applications.retention_before_delete  the deletion date it had before it was deleted, put back if it is
--                               restored. A delete only ever brings the date forward.
--   hiring.applications.copied_from, copied_by, copied_at  the application this one was copied from, so that whoever
--                               copied it can take the copy back (Undo) without the right to delete candidates.
--   hiring.app_job_moves        the job an application was moved out of and how it was there, for Undo. One row per
--                               application, the last move only. It goes with its application.
--
-- application_files.job_id is no longer always the application's job: it is the job the file was uploaded to, which
-- is part of where the file is kept. A move leaves it as it is.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE hiring.applications
    ADD COLUMN deleted_at TIMESTAMPTZ,
    ADD COLUMN deleted_by UUID,
    ADD COLUMN retention_before_delete TIMESTAMPTZ,
    ADD COLUMN copied_from UUID,
    ADD COLUMN copied_by UUID,
    ADD COLUMN copied_at TIMESTAMPTZ;
CREATE INDEX applications_deleted_idx ON hiring.applications (tenant_id, deleted_at) WHERE deleted_at IS NOT NULL;
-- A deleted candidate can apply to the job again, or be copied back to it, at once. Restoring the deleted one then
-- refuses, as they are in the job.
DROP INDEX hiring.applications_job_email_idx;
CREATE UNIQUE INDEX applications_job_email_idx ON hiring.applications (job_id, lower(candidate_email))
    WHERE deleted_at IS NULL;

CREATE TABLE hiring.app_job_moves (
    application_id    UUID        PRIMARY KEY REFERENCES hiring.applications (id) ON DELETE CASCADE,
    tenant_id         UUID        NOT NULL,
    from_job_id       UUID        NOT NULL,
    to_job_id         UUID        NOT NULL,
    from_stage_id     UUID,
    from_status       TEXT        NOT NULL,
    from_status_note  TEXT,
    from_reason       TEXT,
    from_decided_at   TIMESTAMPTZ,
    from_decided_by   UUID,
    from_retention    TIMESTAMPTZ NOT NULL,
    from_retention_before_decision TIMESTAMPTZ,
    -- The reapply block a rejection had put on the candidate, lifted by the move: put back by Undo.
    from_block_until  TIMESTAMPTZ,
    moved_by          UUID        NOT NULL,
    moved_at          TIMESTAMPTZ NOT NULL
);
ALTER TABLE hiring.app_job_moves ENABLE ROW LEVEL SECURITY;
ALTER TABLE hiring.app_job_moves FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON hiring.app_job_moves
    USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS hiring.app_job_moves;
DROP INDEX IF EXISTS hiring.applications_deleted_idx;
-- Fails while a deleted candidate and one who applied again are both in a job; erase the deleted one first.
DROP INDEX IF EXISTS hiring.applications_job_email_idx;
CREATE UNIQUE INDEX applications_job_email_idx ON hiring.applications (job_id, lower(candidate_email));
-- Applications deleted and not yet erased show to the team again; their deletion date (30 days out at most) stays, so
-- the retention task still erases them, files included.
ALTER TABLE hiring.applications
    DROP COLUMN IF EXISTS copied_at,
    DROP COLUMN IF EXISTS copied_by,
    DROP COLUMN IF EXISTS copied_from,
    DROP COLUMN IF EXISTS retention_before_delete,
    DROP COLUMN IF EXISTS deleted_by,
    DROP COLUMN IF EXISTS deleted_at;
-- +goose StatementEnd
