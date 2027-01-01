-- Two more company roles (Roles and permissions v2, 1 January 2027): Co-reviewer, who reviews candidates on the jobs
-- they are assigned to, and DPO, independent and read only. A DPO cannot also be Founder, HR 1 or Legal; the org
-- service checks that (internal/orgstore), because being the Founder comes from owning the company, not from a row here.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE accounts.organization_member_roles
    DROP CONSTRAINT organization_member_roles_role_check,
    ADD CONSTRAINT organization_member_roles_role_check CHECK (role IN
        ('founder', 'hr_1', 'hr_2', 'co_reviewer', 'line_manager', 'payroll', 'employee', 'legal', 'dpo'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM accounts.organization_member_roles WHERE role IN ('co_reviewer', 'dpo');
ALTER TABLE accounts.organization_member_roles
    DROP CONSTRAINT organization_member_roles_role_check,
    ADD CONSTRAINT organization_member_roles_role_check CHECK (role IN
        ('founder', 'hr_1', 'hr_2', 'line_manager', 'payroll', 'employee', 'legal'));
-- +goose StatementEnd
