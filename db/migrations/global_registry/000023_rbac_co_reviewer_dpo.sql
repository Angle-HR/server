-- Roles and permissions v2 (1 January 2027), the sensitive data part: the Co-reviewer and DPO roles, who reads what of
-- a criminal records check, and who sees every candidate's adjustment needs rather than those of their own jobs.
-- The Go matrix (pkg/rbac) must match: TestMatrixMatchesSQLSeed reads this file after 000004, 000008 and 000022.
--
-- application.view and application.stage.change are the v2 names for what the job permissions alone decided until now.
-- They are here so that a DPO does not see candidates through job.view.all, and a Co-reviewer who is a job's recruiter
-- does not decide. Everybody who could do either before still can: Legal (view) and Line manager and Legal (stages) hold
-- more than v2 gives them, until the rest of v2 is built.

-- +goose Up
-- +goose StatementBegin
INSERT INTO rbac.roles (slug, name) VALUES ('co_reviewer', 'Co-reviewer'), ('dpo', 'DPO') ON CONFLICT DO NOTHING;

INSERT INTO rbac.role_permissions (role, permission) VALUES
    ('co_reviewer', 'job.view.assigned'),
    ('co_reviewer', 'form.adjustments.view_operational'),
    ('co_reviewer', 'application.view'),
    ('dpo', 'job.view.all'),
    ('dpo', 'job.view.assigned'),
    ('dpo', 'job.view.published_internal'),
    ('dpo', 'job.access.view_list'),
    ('dpo', 'job.audit.view'),
    ('dpo', 'form.edi.view_aggregate'),
    ('dpo', 'form.adjustments.view_health'),
    ('dpo', 'form.vetting.view_outcome'),
    ('dpo', 'form.vetting.view_report'),
    ('founder', 'form.vetting.view_outcome'),
    ('hr_1', 'form.vetting.view_outcome'),
    ('legal', 'form.vetting.view_outcome'),
    ('legal', 'form.vetting.view_report'),
    ('hr_1', 'form.adjustments.view_operational_any'),
    ('legal', 'form.adjustments.view_operational_any'),
    ('founder', 'application.view'),
    ('hr_1', 'application.view'),
    ('hr_2', 'application.view'),
    ('line_manager', 'application.view'),
    ('legal', 'application.view'),
    ('founder', 'application.stage.change'),
    ('hr_1', 'application.stage.change'),
    ('hr_2', 'application.stage.change'),
    ('line_manager', 'application.stage.change'),
    ('legal', 'application.stage.change')
ON CONFLICT DO NOTHING;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM rbac.role_permissions WHERE permission IN ('form.vetting.view_outcome', 'form.vetting.view_report',
    'form.adjustments.view_operational_any', 'application.view', 'application.stage.change');
DELETE FROM rbac.roles WHERE slug IN ('co_reviewer', 'dpo');
-- +goose StatementEnd
