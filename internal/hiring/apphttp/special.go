package apphttp

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/pkg/response"
)

var _ = apidoc.ErrorEnvelope{}

type (
	// SpecialAnswersRequest says why the answers are being opened.
	SpecialAnswersRequest struct {
		// Reason is required and is kept in the audit log.
		Reason string `json:"reason" enums:"arrange_adjustments,candidate_request,complaint_or_claim,legal_duty,compliance_review"`
	}
	// SpecialAnswersEnvelope holds one candidate's special category answers.
	SpecialAnswersEnvelope struct {
		Data applications.SpecialAnswers `json:"data"`
	}
	// AdjustmentsEnvelope holds what adjustments a candidate needs.
	AdjustmentsEnvelope struct {
		Data applications.Adjustments `json:"data"`
	}
	// SpecialSummaryEnvelope holds a job's race and religion totals.
	SpecialSummaryEnvelope struct {
		Data applications.SpecialSummary `json:"data"`
	}
)

func (h *Handler) registerSpecialJobRoutes(r chi.Router) {
	r.Get("/applications/special-answers/summary", h.specialSummary)
	r.Get("/applications/{app_id}/adjustments", h.getAdjustments)
	// A POST, because opening a case is something somebody does, not a page they pass.
	r.Post("/applications/{app_id}/special-answers", h.openSpecialAnswers)
}

// openSpecialAnswers godoc
//
//	@Summary		Open a candidate's special category answers
//	@Description	Health and criminal records answers, which the application itself never shows. For Legal and the DPO: form.adjustments.view_health for health, form.vetting.view_report for criminal records. Race and religion answers are never returned for a named candidate, only as totals. Every call is recorded in the job's audit log with the reason and the categories, also when the candidate answered nothing. 503 when the region has no key to open them.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string							true	"Job id"
//	@Param			app_id	path		string							true	"Application id"
//	@Param			body	body		apphttp.SpecialAnswersRequest	true	"Why the answers are needed"
//	@Success		200		{object}	apphttp.SpecialAnswersEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		503		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/special-answers [post]
func (h *Handler) openSpecialAnswers(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req SpecialAnswersRequest
	if !decodeBody(w, r, &req) {
		return
	}
	out, err := svc.SpecialAnswers(r.Context(), c, jobID(r), chi.URLParam(r, "app_id"), req.Reason)
	if err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	response.Success(w, r, http.StatusOK, out)
}

// getAdjustments godoc
//
//	@Summary		What adjustments a candidate needs
//	@Description	The answer to the form's adjustments question, for the people hiring. Never another health answer. Needs form.adjustments.view_operational and being on the job (its creator or its team); with form.adjustments.view_operational_any (HR 1 and Legal), any job. A DPO reads it with the other health answers, giving a reason. `needs` is empty when the candidate asked for nothing. Every call is recorded in the job's audit log. 503 when the region has no key to open answers.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string	true	"Job id"
//	@Param			app_id	path		string	true	"Application id"
//	@Success		200		{object}	apphttp.AdjustmentsEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		503		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/adjustments [get]
func (h *Handler) getAdjustments(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	out, err := svc.Adjustments(r.Context(), c, jobID(r), chi.URLParam(r, "app_id"))
	if err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	response.Success(w, r, http.StatusOK, out)
}

// specialSummary godoc
//
//	@Summary		Race and religion totals of a job
//	@Description	How many candidates chose each option of the job's race and religion questions. A group under `min_group` is hidden and has no count; when only one would be, the next smallest is hidden too. Written answers are left out. Needs form.edi.view_aggregate (Founder, Legal and DPO). Every call is recorded in the job's audit log. 503 when the region has no key to open the answers.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id	path		string	true	"Job id"
//	@Success		200	{object}	apphttp.SpecialSummaryEnvelope
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		503	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/special-answers/summary [get]
func (h *Handler) specialSummary(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	out, err := svc.SpecialSummary(r.Context(), c, jobID(r))
	if err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	response.Success(w, r, http.StatusOK, out)
}
