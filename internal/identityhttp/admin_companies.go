package identityhttp

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	orgv1 "github.com/Angle-HR/server/gen/openhr/org/v1"
	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/auth"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/response"
)

var _ = apidoc.ErrorEnvelope{}

// CompanyDeleter is what an OrgReview may also do: delete a company in org (AdminOrgService.DeleteCompany). Only
// the gRPC implementation (ORG_APPLY=grpc) has it; identity never touches org's tables to delete.
type CompanyDeleter interface {
	DeleteCompany(ctx context.Context, companyID string, reg region.Region, adminID, reason string) (time.Time, bool, error)
}

// DeleteCompany implements CompanyDeleter over AdminOrgService.
func (o *OrgGRPC) DeleteCompany(ctx context.Context, companyID string, reg region.Region, adminID, reason string) (time.Time, bool, error) {
	resp, err := o.Client.DeleteCompany(ctx, &orgv1.DeleteCompanyRequest{
		CompanyId: companyID, Region: string(reg), AdminId: adminID, Reason: reason,
	})
	if err != nil {
		return time.Time{}, false, grpcToAppError(err)
	}
	return resp.GetDeletedAt().AsTime(), resp.GetAlreadyDeleted(), nil
}

// AdminDeleteCompanyRequest is the optional body of DELETE /admin/companies/{id}.
type AdminDeleteCompanyRequest struct {
	Reason string `json:"reason"`
}

// AdminDeleteCompanyData is the answer of DELETE /admin/companies/{id}.
type AdminDeleteCompanyData struct {
	CompanyID      string `json:"company_id"`
	DeletedAt      string `json:"deleted_at"`
	AlreadyDeleted bool   `json:"already_deleted"`
}

// AdminDeleteCompanyEnvelope wraps AdminDeleteCompanyData.
type AdminDeleteCompanyEnvelope struct {
	Data AdminDeleteCompanyData `json:"data"`
}

// deleteCompany godoc
//
//	@Summary		Delete a company
//	@Description	Superadmin only. Org marks the company deleted and emits org.company.deleted.v1; applications and hiring remove their data when they consume it. Repeating it is harmless. Needs ORG_APPLY=grpc.
//	@Tags			admin/companies
//	@Accept			json
//	@Produce		json
//	@Security		AdminSessionCookie
//	@Param			id		path		string	true	"Company ID"
//	@Param			region	query		string	true	"Company region (uk, us, eu, africa, asia)"
//	@Success		200		{object}	identityhttp.AdminDeleteCompanyEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/admin/companies/{id} [delete]
func (h *AdminHandler) deleteCompany(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := uuid.Parse(id); err != nil {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "invalid company id"))
		return
	}
	reg, err := region.ParseRegion(r.URL.Query().Get("region"))
	if err != nil || reg == region.RegionGlobal {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "region is required: uk, us, eu, africa or asia"))
		return
	}
	var body AdminDeleteCompanyRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			response.Error(w, r, apperror.InvalidBody(err))
			return
		}
	}
	adminID, _, _, ok := auth.AdminFromContext(r.Context())
	if !ok {
		response.Error(w, r, apperror.ErrUnauthorized)
		return
	}
	del, ok := h.Org.(CompanyDeleter)
	if !ok {
		response.Error(w, r, errUnavailable)
		return
	}
	at, already, err := del.DeleteCompany(r.Context(), id, reg, adminID.String(), body.Reason)
	if err != nil {
		response.Error(w, r, err)
		return
	}
	h.audit(r, "company.delete", "company", id, map[string]any{"region": string(reg), "reason": body.Reason, "already_deleted": already})
	response.Success(w, r, http.StatusOK, AdminDeleteCompanyData{
		CompanyID: id, DeletedAt: at.UTC().Format(time.RFC3339), AlreadyDeleted: already,
	})
}

// CompanyReactivator is what an OrgReview may also do: undo a deletion in org (AdminOrgService.ReactivateCompany).
type CompanyReactivator interface {
	ReactivateCompany(ctx context.Context, companyID string, reg region.Region, adminID, reason string) (time.Time, bool, error)
}

// ReactivateCompany implements CompanyReactivator over AdminOrgService.
func (o *OrgGRPC) ReactivateCompany(ctx context.Context, companyID string, reg region.Region, adminID, reason string) (time.Time, bool, error) {
	resp, err := o.Client.ReactivateCompany(ctx, &orgv1.ReactivateCompanyRequest{
		CompanyId: companyID, Region: string(reg), AdminId: adminID, Reason: reason,
	})
	if err != nil {
		return time.Time{}, false, grpcToAppError(err)
	}
	return resp.GetReactivatedAt().AsTime(), resp.GetAlreadyActive(), nil
}

// AdminReactivateCompanyData is the answer of POST /admin/companies/{id}/reactivate.
type AdminReactivateCompanyData struct {
	CompanyID     string `json:"company_id"`
	ReactivatedAt string `json:"reactivated_at"`
	AlreadyActive bool   `json:"already_active"`
}

// AdminReactivateCompanyEnvelope wraps AdminReactivateCompanyData.
type AdminReactivateCompanyEnvelope struct {
	Data AdminReactivateCompanyData `json:"data"`
}

// reactivateCompany godoc
//
//	@Summary		Reactivate a deleted company
//	@Description	Superadmin only. Org clears the deletion and emits org.company.reactivated.v1. Data applications and hiring removed when the company was deleted does not come back. Repeating it is harmless. Needs ORG_APPLY=grpc.
//	@Tags			admin/companies
//	@Accept			json
//	@Produce		json
//	@Security		AdminSessionCookie
//	@Param			id		path		string	true	"Company ID"
//	@Param			region	query		string	true	"Company region (uk, us, eu, africa, asia)"
//	@Success		200		{object}	identityhttp.AdminReactivateCompanyEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/admin/companies/{id}/reactivate [post]
func (h *AdminHandler) reactivateCompany(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := uuid.Parse(id); err != nil {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "invalid company id"))
		return
	}
	reg, err := region.ParseRegion(r.URL.Query().Get("region"))
	if err != nil || reg == region.RegionGlobal {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "region is required: uk, us, eu, africa or asia"))
		return
	}
	var body AdminDeleteCompanyRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			response.Error(w, r, apperror.InvalidBody(err))
			return
		}
	}
	adminID, _, _, ok := auth.AdminFromContext(r.Context())
	if !ok {
		response.Error(w, r, apperror.ErrUnauthorized)
		return
	}
	rea, ok := h.Org.(CompanyReactivator)
	if !ok {
		response.Error(w, r, errUnavailable)
		return
	}
	at, already, err := rea.ReactivateCompany(r.Context(), id, reg, adminID.String(), body.Reason)
	if err != nil {
		response.Error(w, r, err)
		return
	}
	h.audit(r, "company.reactivate", "company", id, map[string]any{"region": string(reg), "reason": body.Reason, "already_active": already})
	response.Success(w, r, http.StatusOK, AdminReactivateCompanyData{
		CompanyID: id, ReactivatedAt: at.UTC().Format(time.RFC3339), AlreadyActive: already,
	})
}

// ---- listing and manual verification ----

// AdminCompanyItem is one row of GET /admin/companies.
type AdminCompanyItem struct {
	CompanyID          string    `json:"company_id"`
	Region             string    `json:"region"`
	LegalName          string    `json:"legal_name"`
	Kind               string    `json:"kind"`
	VerificationStatus string    `json:"verification_status"`
	OwnerEmail         string    `json:"owner_email"`
	CreatedAt          time.Time `json:"created_at"`
}

// AdminCompanyQuery narrows the companies listed.
type AdminCompanyQuery struct {
	Query, Status, Kind string
	Limit, Offset       int
}

// CompanyLister is what an OrgReview may also do: list one region's organizations (AdminOrgService.ListCompaniesForAdmin).
type CompanyLister interface {
	ListCompanies(ctx context.Context, reg region.Region, q AdminCompanyQuery) ([]AdminCompanyItem, error)
}

// ListCompanies implements CompanyLister over AdminOrgService.
func (o *OrgGRPC) ListCompanies(ctx context.Context, reg region.Region, q AdminCompanyQuery) ([]AdminCompanyItem, error) {
	resp, err := o.Client.ListCompaniesForAdmin(ctx, &orgv1.ListCompaniesForAdminRequest{
		Region: string(reg), Query: q.Query, Status: q.Status, Kind: q.Kind, Limit: int32(q.Limit), Offset: int32(q.Offset),
	})
	if err != nil {
		return nil, grpcToAppError(err)
	}
	out := make([]AdminCompanyItem, 0, len(resp.GetCompanies()))
	for _, c := range resp.GetCompanies() {
		out = append(out, AdminCompanyItem{
			CompanyID: c.GetCompanyId(), Region: c.GetRegion(), LegalName: c.GetLegalName(), Kind: c.GetKind(),
			VerificationStatus: c.GetVerificationStatus(), OwnerEmail: c.GetOwnerEmail(), CreatedAt: c.GetCreatedAt().AsTime(),
		})
	}
	return out, nil
}

// AdminCompanyListEnvelope wraps the companies listed.
type AdminCompanyListEnvelope struct {
	Data []AdminCompanyItem `json:"data"`
}

const maxCompanyPage = 100

// listCompanies godoc
//
//	@Summary		List companies and personal organizations
//	@Description	The organizations of one region, or of every region when `region` is empty, newest first, with their verification status. `q` matches the legal name or the owner's email. Needs ORG_APPLY=grpc.
//	@Tags			admin/companies
//	@Produce		json
//	@Security		AdminSessionCookie
//	@Param			region	query		string	false	"uk, us, eu, africa or asia"
//	@Param			q		query		string	false	"Legal name or owner email"
//	@Param			status	query		string	false	"not_started, pending, verified or failed"
//	@Param			kind	query		string	false	"business or individual"
//	@Param			limit	query		int		false	"Page size (default 50, at most 100)"
//	@Param			offset	query		int		false	"Rows to skip"
//	@Success		200		{object}	identityhttp.AdminCompanyListEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Router			/admin/companies [get]
func (h *AdminHandler) listCompanies(w http.ResponseWriter, r *http.Request) {
	lister, ok := h.Org.(CompanyLister)
	if !ok {
		response.Error(w, r, errUnavailable)
		return
	}
	qs := r.URL.Query()
	q := AdminCompanyQuery{
		Query: strings.TrimSpace(qs.Get("q")), Status: qs.Get("status"), Kind: qs.Get("kind"),
		Limit: parseLimit(qs.Get("limit"), defaultPageLimit, maxCompanyPage), Offset: parseLimit(qs.Get("offset"), 0, maxPageOffset),
	}
	if q.Status != "" && q.Status != "not_started" && q.Status != "pending" && q.Status != "verified" && q.Status != "failed" {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "status must be not_started, pending, verified or failed"))
		return
	}
	if q.Kind != "" && q.Kind != "business" && q.Kind != "individual" {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "kind must be business or individual"))
		return
	}
	regions := region.All()
	if raw := qs.Get("region"); raw != "" {
		reg, err := region.ParseRegion(raw)
		if err != nil || reg == region.RegionGlobal {
			response.Error(w, r, apperror.New(apperror.CodeValidationError, "region must be uk, us, eu, africa or asia"))
			return
		}
		regions = []region.Region{reg}
	}
	// Each region answers its own first rows; the page is cut from the merged list.
	per := AdminCompanyQuery{Query: q.Query, Status: q.Status, Kind: q.Kind, Limit: min(q.Offset+q.Limit, maxCompanyPage)}
	if len(regions) == 1 {
		per.Limit, per.Offset = q.Limit, q.Offset
	}
	var (
		items   = []AdminCompanyItem{}
		lastErr error
		answers int
	)
	for _, reg := range regions {
		rows, err := lister.ListCompanies(r.Context(), reg, per)
		if err != nil {
			lastErr = err
			continue
		}
		answers++
		items = append(items, rows...)
	}
	if answers == 0 && lastErr != nil {
		response.Error(w, r, lastErr)
		return
	}
	if len(regions) > 1 {
		sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
		items = items[min(q.Offset, len(items)):]
		if len(items) > q.Limit {
			items = items[:q.Limit]
		}
	}
	response.Success(w, r, http.StatusOK, items)
}

// CompanyVerifier is what an OrgReview may also do: verify an organization on a reviewer's own checks
// (AdminOrgService.VerifyCompanyManually).
type CompanyVerifier interface {
	VerifyCompanyManually(ctx context.Context, companyID string, reg region.Region, reviewerID, note string) (string, error)
}

// VerifyCompanyManually implements CompanyVerifier over AdminOrgService.
func (o *OrgGRPC) VerifyCompanyManually(ctx context.Context, companyID string, reg region.Region, reviewerID, note string) (string, error) {
	resp, err := o.Client.VerifyCompanyManually(ctx, &orgv1.VerifyCompanyManuallyRequest{
		CompanyId: companyID, Region: string(reg), ReviewerAdminId: reviewerID, Note: note,
	})
	if err != nil {
		return "", grpcToAppError(err)
	}
	if resp.GetStatus() == orgv1.KybStatus_KYB_STATUS_VERIFIED {
		return "verified", nil
	}
	return "failed", nil
}

// AdminVerifyCompanyRequest is the body of POST /admin/companies/{id}/verify.
type AdminVerifyCompanyRequest struct {
	Note string `json:"note"`
}

// AdminVerifyCompanyData is the answer of POST /admin/companies/{id}/verify.
type AdminVerifyCompanyData struct {
	CompanyID string `json:"company_id"`
	Status    string `json:"status"`
}

// AdminVerifyCompanyEnvelope wraps AdminVerifyCompanyData.
type AdminVerifyCompanyEnvelope struct {
	Data AdminVerifyCompanyData `json:"data"`
}

// verifyCompany godoc
//
//	@Summary		Verify a company or individual by hand
//	@Description	Verifies any organization that is not verified yet, whatever state its case is in, including one that never submitted details. The note says what was checked and is kept in the case history with the reviewer. A review item still open is closed. The company gets no email. Needs ORG_APPLY=grpc.
//	@Tags			admin/companies
//	@Accept			json
//	@Produce		json
//	@Security		AdminSessionCookie
//	@Param			id		path		string								true	"Company ID"
//	@Param			region	query		string								true	"Company region (uk, us, eu, africa, asia)"
//	@Param			body	body		identityhttp.AdminVerifyCompanyRequest	true	"What was checked"
//	@Success		200		{object}	identityhttp.AdminVerifyCompanyEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		409		{object}	apidoc.ErrorEnvelope
//	@Router			/admin/companies/{id}/verify [post]
func (h *AdminHandler) verifyCompany(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := uuid.Parse(id); err != nil {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "invalid company id"))
		return
	}
	reg, err := region.ParseRegion(r.URL.Query().Get("region"))
	if err != nil || reg == region.RegionGlobal {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "region is required: uk, us, eu, africa or asia"))
		return
	}
	var body AdminVerifyCompanyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
		response.Error(w, r, apperror.InvalidBody(err))
		return
	}
	body.Note = strings.TrimSpace(body.Note)
	if body.Note == "" || utf8.RuneCountInString(body.Note) > 1000 {
		response.Error(w, r, apperror.NewWithDetails(apperror.CodeValidationError, apperror.MsgInvalidRequest,
			map[string]any{"fields": []map[string]string{{"path": "note", "message": "say what you checked, in at most 1000 characters"}}}))
		return
	}
	reviewerID, _, _, ok := auth.AdminFromContext(r.Context())
	if !ok {
		response.Error(w, r, apperror.ErrUnauthorized)
		return
	}
	v, ok := h.Org.(CompanyVerifier)
	if !ok {
		response.Error(w, r, errUnavailable)
		return
	}
	status, err := v.VerifyCompanyManually(r.Context(), id, reg, reviewerID.String(), body.Note)
	if err != nil {
		response.Error(w, r, err)
		return
	}
	h.audit(r, "company.verify_manually", "company", id, map[string]any{"region": string(reg), "note": body.Note})
	response.Success(w, r, http.StatusOK, AdminVerifyCompanyData{CompanyID: id, Status: status})
}
