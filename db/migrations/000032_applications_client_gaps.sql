-- What the hiring screens do that the applications service could not keep yet.
--
--   hiring.applications.retention_before_decision  the deletion date an application had before it was decided. A
--                               decision pulls the date forward; reopening the application puts this one back, so a
--                               date is still never later than the one the candidate was first given. NULL for an
--                               application that is open, or was decided before this migration: reopening one of those
--                               keeps the date it has.
--   hiring.app_interviews.title, event_type  a name for the event, seen by the team only, and what it is: a phone
--                               call, an interview, or an internal meeting the candidate is not told about. '' for
--                               interviews made without them.
--   hiring.app_email_templates.stages, visibility  the stage kinds a template is for, and whether the whole team or
--                               only the person who made it can see it
--   hiring.app_assignees        the people looking after an application. It goes with its application.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE hiring.applications ADD COLUMN retention_before_decision TIMESTAMPTZ;

ALTER TABLE hiring.app_interviews
    ADD COLUMN title TEXT NOT NULL DEFAULT '',
    ADD COLUMN event_type TEXT NOT NULL DEFAULT '',
    ADD CONSTRAINT app_interviews_title_check CHECK (char_length(title) <= 200),
    ADD CONSTRAINT app_interviews_event_type_check CHECK (event_type IN ('', 'phone', 'interview', 'internal'));

ALTER TABLE hiring.app_email_templates
    ADD COLUMN stages TEXT[] NOT NULL DEFAULT '{}',
    ADD COLUMN visibility TEXT NOT NULL DEFAULT 'everyone',
    ADD CONSTRAINT app_email_templates_stages_check CHECK (cardinality(stages) <= 8),
    ADD CONSTRAINT app_email_templates_visibility_check
        CHECK (visibility = 'everyone' OR (visibility = 'me' AND created_by IS NOT NULL));
-- A name is unique among what a person can see of their own and among the team's. One index for both would tell
-- somebody that a private template they cannot see has that name.
DROP INDEX hiring.app_email_templates_name_idx;
CREATE UNIQUE INDEX app_email_templates_name_idx ON hiring.app_email_templates (tenant_id, lower(name))
    WHERE visibility = 'everyone';
CREATE UNIQUE INDEX app_email_templates_own_name_idx ON hiring.app_email_templates (tenant_id, created_by, lower(name))
    WHERE visibility = 'me';

CREATE TABLE hiring.app_assignees (
    application_id UUID        NOT NULL REFERENCES hiring.applications (id) ON DELETE CASCADE,
    user_id        UUID        NOT NULL,
    tenant_id      UUID        NOT NULL,
    assigned_by    UUID,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (application_id, user_id)
);
ALTER TABLE hiring.app_assignees ENABLE ROW LEVEL SECURITY;
ALTER TABLE hiring.app_assignees FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON hiring.app_assignees
    USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS hiring.app_assignees;

-- Without visibility every template is the team's again. Private ones are renamed, as their names may be taken.
DO $$
DECLARE
    org UUID;
BEGIN
    FOR org IN SELECT id FROM accounts.organizations LOOP
        PERFORM set_config('app.tenant_id', org::text, true);
        UPDATE hiring.app_email_templates SET name = left(name, 50) || ' ' || left(id::text, 8) WHERE tenant_id = org AND visibility = 'me';
    END LOOP;
    PERFORM set_config('app.tenant_id', '', true);
END $$;
DROP INDEX IF EXISTS hiring.app_email_templates_own_name_idx;
DROP INDEX IF EXISTS hiring.app_email_templates_name_idx;
ALTER TABLE hiring.app_email_templates
    DROP CONSTRAINT IF EXISTS app_email_templates_visibility_check,
    DROP CONSTRAINT IF EXISTS app_email_templates_stages_check,
    DROP COLUMN IF EXISTS visibility,
    DROP COLUMN IF EXISTS stages;
CREATE UNIQUE INDEX app_email_templates_name_idx ON hiring.app_email_templates (tenant_id, lower(name));

ALTER TABLE hiring.app_interviews
    DROP CONSTRAINT IF EXISTS app_interviews_event_type_check,
    DROP CONSTRAINT IF EXISTS app_interviews_title_check,
    DROP COLUMN IF EXISTS event_type,
    DROP COLUMN IF EXISTS title;
ALTER TABLE hiring.applications DROP COLUMN IF EXISTS retention_before_decision;
-- +goose StatementEnd
