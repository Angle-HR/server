// Package rbac holds the permission keys the server checks. Handlers check
// permissions, never role names, so role-to-permission mapping can change in data.
package rbac

// Permission is a named capability such as "job.publish.external".
type Permission string

// Job and form permissions used by the hiring domain.
const (
	JobCreate                 Permission = "job.create"
	JobEditDraft              Permission = "job.edit.draft"
	JobEditPublished          Permission = "job.edit.published"
	JobPublishExternal        Permission = "job.publish.external"
	JobApprove                Permission = "job.approve"
	JobArchive                Permission = "job.archive"
	JobExport                 Permission = "job.export"
	JobManageAny              Permission = "job.manage_any"
	JobStatusChange           Permission = "job.status.change"
	JobCollaboratorAdd        Permission = "job.collaborator.add"
	JobCollaboratorAddLimited Permission = "job.collaborator.add_limited"
	JobRoleAssign             Permission = "job.role.assign"
	JobAudit                  Permission = "job.audit.view"
	JobViewAll                Permission = "job.view.all"
	JobViewAssigned           Permission = "job.view.assigned"
	JobAccessViewList         Permission = "job.access.view_list"
	JobJurisdictionSet        Permission = "job.jurisdiction.set"
	JobSalaryRangeSet         Permission = "job.salary_range.set"
	JobRetentionSet           Permission = "job.retention.set"
	JobResidencyRegionSet     Permission = "job.residency.region.set"
	FormAutomatedScreening    Permission = "form.automated_screening.enable"
	FormEDIModuleEnable       Permission = "form.edi_module.enable"
	FormHealthQuestionAdd     Permission = "form.health_question.add"
	FormEDIViewAggregate      Permission = "form.edi.view_aggregate"
	// FormAdjustmentsViewNeeds reads what adjustments a candidate needs, on the holder's own jobs; with
	// FormAdjustmentsViewNeedsAny, on every job they see. FormAdjustmentsViewHealth reads health answers, one candidate
	// at a time and with a reason.
	FormAdjustmentsViewNeeds    Permission = "form.adjustments.view_operational"
	FormAdjustmentsViewNeedsAny Permission = "form.adjustments.view_operational_any"
	FormAdjustmentsViewHealth   Permission = "form.adjustments.view_health"
	// FormVettingViewOutcome reads whether a criminal records check is clear (no endpoint yet: nothing stores one);
	// FormVettingViewReport reads what is behind it, one candidate at a time and with a reason.
	FormVettingViewOutcome Permission = "form.vetting.view_outcome"
	FormVettingViewReport  Permission = "form.vetting.view_report"
	FormPrivacyNotice      Permission = "form.privacy_notice.generate"
)

// Candidate permissions. Which jobs they apply to follows job.view.all and job.view.assigned.
const (
	// ApplicationView opens candidates at all: a DPO sees every job, and no candidate through it.
	ApplicationView Permission = "application.view"
	// ApplicationStageChange lets the people a job trusts with decisions make them; without it nobody can.
	ApplicationStageChange Permission = "application.stage.change"
)

// Member management and ownership permissions (7 Oct answers).
const (
	MemberInvite             Permission = "member.invite"
	MemberRoleAssign         Permission = "member.role.assign"
	MemberRemove             Permission = "member.remove"
	AccountOwnershipTransfer Permission = "account.ownership.transfer"
	AccountAgreementsAccept  Permission = "account.agreements.accept"
	// OrgProfileEdit changes the company's public profile and its careers page address.
	OrgProfileEdit Permission = "org.profile.edit"
)

// Never-granted permissions: no endpoint exists for these, listed so a typo cannot grant them.
const (
	JobDeleteHard     Permission = "job.delete.hard"
	FormAskPayHistory Permission = "form.ask_pay_history"
	FormEDIViewNamed  Permission = "form.edi.view_named"
)

// Role is one of the nine organization roles. A member can hold several.
type Role string

// Organization roles.
const (
	RoleFounder     Role = "founder"
	RoleHR1         Role = "hr_1"
	RoleHR2         Role = "hr_2"
	RoleCoReviewer  Role = "co_reviewer"
	RoleLineManager Role = "line_manager"
	RolePayroll     Role = "payroll"
	RoleEmployee    Role = "employee"
	RoleLegal       Role = "legal"
	RoleDPO         Role = "dpo"
)

// Conflict returns a role that cannot be held together with the others, and why, or "" when they all can. A DPO is
// independent of whoever decides what happens to personal data, so never a Founder, HR 1 or Legal too.
func Conflict(roles []string) string {
	dpo, with := false, ""
	for _, r := range roles {
		switch Role(r) {
		case RoleDPO:
			dpo = true
		case RoleFounder, RoleHR1, RoleLegal:
			with = r
		}
	}
	if dpo && with != "" {
		return "a DPO cannot also be " + with
	}
	return ""
}

// Set is the resolved permissions of a caller, loaded once per request.
type Set map[Permission]struct{}

// NewSet builds a Set. Never-granted permissions are dropped.
func NewSet(perms ...Permission) Set {
	s := make(Set, len(perms))
	for _, p := range perms {
		if p == JobDeleteHard || p == FormAskPayHistory || p == FormEDIViewNamed {
			continue
		}
		s[p] = struct{}{}
	}
	return s
}

// Has reports whether the set grants p.
func (s Set) Has(p Permission) bool {
	_, ok := s[p]
	return ok
}
