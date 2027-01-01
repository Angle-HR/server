package apphttp

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/hiring/applications"
)

var _ = apidoc.ErrorEnvelope{}

type (
	// EditedEnvelope is the application after an edit.
	EditedEnvelope struct {
		Data applications.Detail `json:"data"`
	}
	// CopyEnvelope is the id of the copy.
	CopyEnvelope struct {
		Data CopyResult `json:"data"`
	}
)

// CopyResult is the copy of an application.
type CopyResult struct {
	ID string `json:"id"`
}

// registerCandidateJobRoutes mounts editing, moving, copying and deleting a candidate. r is the router of /jobs/{id}.
func (h *Handler) registerCandidateJobRoutes(r chi.Router) {
	r.Patch("/applications/{app_id}", h.editCandidate)
	r.Delete("/applications/{app_id}", h.deleteApplication)
	r.Post("/applications/{app_id}/restore", h.restoreApplication)
	r.Post("/applications/{app_id}/job", h.changeJob)
	r.Delete("/applications/{app_id}/job", h.undoChangeJob)
	r.Post("/applications/{app_id}/copy", h.copyApplication)
}

// editCandidate godoc
//
//	@Summary		Put right a candidate's name, email and phone
//	@Description	All three are sent; phone is E.164 or "" for none. The application's answers change with it. An edit that changes something is written to the timeline (`candidate_edited`, with old and new values) and the audit log (the fields only). Refused when another candidate of the job has the email (409), or with a phone when the job's form has no phone question. Needs the right to decide the application. Returns the application.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string							true	"Job id"
//	@Param			app_id	path		string							true	"Application id"
//	@Param			body	body		applications.CandidateFields	true	"Details"
//	@Success		200		{object}	apphttp.EditedEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		409		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id} [patch]
func (h *Handler) editCandidate(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req applications.CandidateFields
	if !decodeBody(w, r, &req) {
		return
	}
	if _, err := svc.EditCandidate(r.Context(), c, jobID(r), appID(r), req); err != nil {
		finish(w, r, http.StatusOK, nil, err)
		return
	}
	d, err := svc.Get(r.Context(), c, jobID(r), appID(r))
	finish(w, r, http.StatusOK, d, err)
}

// JobRequest names the other job.
type JobRequest struct {
	JobID string `json:"job_id"`
}

// changeJob godoc
//
//	@Summary		Move an application to another job
//	@Description	Into the other job's Applied stage, with its notes, emails, interviews, tags and timeline. The other job must be published or paused, and the caller must be able to decide on both. A disqualified candidate is reopened (its decision and reapply block go, a rejection email still waiting is stopped); a withdrawn, hired or flagged one, or one with an offer still out, is refused. `DELETE` on the same path, asked of the other job, takes the move back within 15 minutes.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path	string				true	"Job id"
//	@Param			app_id	path	string				true	"Application id"
//	@Param			body	body	apphttp.JobRequest	true	"The other job"
//	@Success		204
//	@Failure		400	{object}	apidoc.ErrorEnvelope
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/job [post]
func (h *Handler) changeJob(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req JobRequest
	if !decodeBody(w, r, &req) {
		return
	}
	finishEmpty(w, r, svc.ChangeJob(r.Context(), c, jobID(r), appID(r), req.JobID))
}

// undoChangeJob godoc
//
//	@Summary		Take back a move to another job
//	@Description	Asked of the job the application is in now. It goes back to the job, stage and status it had, its decision included; emails the move stopped stay stopped. Within 15 minutes of the move, by whoever made it or somebody with job.manage_any.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path	string	true	"Job id"
//	@Param			app_id	path	string	true	"Application id"
//	@Success		204
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/job [delete]
func (h *Handler) undoChangeJob(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	finishEmpty(w, r, svc.UndoChangeJob(r.Context(), c, jobID(r), appID(r)))
}

// copyApplication godoc
//
//	@Summary		Copy an application to another job
//	@Description	A new application in the other job's Applied stage with what the candidate sent: details, answers and files. Nothing the team added goes with it, nor special category answers. The candidate stays in this job. Whoever made the copy can delete it within 15 minutes (Undo). The other job must be published or paused.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string				true	"Job id"
//	@Param			app_id	path		string				true	"Application id"
//	@Param			body	body		apphttp.JobRequest	true	"The other job"
//	@Success		201		{object}	apphttp.CopyEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		409		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/copy [post]
func (h *Handler) copyApplication(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req JobRequest
	if !decodeBody(w, r, &req) {
		return
	}
	id, err := svc.CopyApplication(r.Context(), c, jobID(r), appID(r), req.JobID)
	finish(w, r, http.StatusCreated, CopyResult{ID: id}, err)
}

// deleteApplication godoc
//
//	@Summary		Delete an application
//	@Description	It is hidden at once and erased with its files 30 days later, unless restored. Needs job.manage_any, or to have copied it in the last 15 minutes. Refused while an offer is out.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path	string	true	"Job id"
//	@Param			app_id	path	string	true	"Application id"
//	@Success		204
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id} [delete]
func (h *Handler) deleteApplication(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	finishEmpty(w, r, svc.DeleteApplication(r.Context(), c, jobID(r), appID(r)))
}

// restoreApplication godoc
//
//	@Summary		Restore a deleted application
//	@Description	Within 30 days of the delete, as it was. Needs job.manage_any, or to have deleted it. Refused when the candidate has applied to the job again since (409).
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path	string	true	"Job id"
//	@Param			app_id	path	string	true	"Application id"
//	@Success		204
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/restore [post]
func (h *Handler) restoreApplication(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	finishEmpty(w, r, svc.RestoreApplication(r.Context(), c, jobID(r), appID(r)))
}

// finishEmpty answers 204, or the error.
func finishEmpty(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		finish(w, r, http.StatusOK, nil, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
