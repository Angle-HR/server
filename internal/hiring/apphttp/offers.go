package apphttp

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/response"
)

var _ = apidoc.ErrorEnvelope{}

// Envelopes for the API documentation.
type (
	// OffersEnvelope is a list of offers.
	OffersEnvelope struct {
		Data []applications.Offer `json:"data"`
	}
	// OfferEnvelope is one offer.
	OfferEnvelope struct {
		Data applications.Offer `json:"data"`
	}
	// OfferTemplatesEnvelope is a list of offer templates.
	OfferTemplatesEnvelope struct {
		Data []applications.OfferTemplate `json:"data"`
	}
	// OfferTemplateEnvelope is one offer template.
	OfferTemplateEnvelope struct {
		Data applications.OfferTemplate `json:"data"`
	}
	// OfferEventsEnvelope is the audit trail of an offer.
	OfferEventsEnvelope struct {
		Data []applications.OfferEvent `json:"data"`
	}
	// ContractFileEnvelope is an uploaded contract.
	ContractFileEnvelope struct {
		Data applications.ContractFile `json:"data"`
	}
	// PublicOfferEnvelope is an offer as the candidate sees it.
	PublicOfferEnvelope struct {
		Data applications.PublicOffer `json:"data"`
	}
)

func (h *Handler) registerOfferJobRoutes(r chi.Router) {
	r.Get("/applications/{app_id}/offers", h.listOffers)
	r.Post("/applications/{app_id}/offers", h.createOffer)
	r.Patch("/applications/{app_id}/offers/{offer_id}", h.updateOffer)
	r.Delete("/applications/{app_id}/offers/{offer_id}", h.deleteOffer)
	r.Post("/applications/{app_id}/offers/{offer_id}/file", h.uploadOfferFile)
	r.Post("/applications/{app_id}/offers/{offer_id}/send", h.sendOffer)
	r.Post("/applications/{app_id}/offers/{offer_id}/withdraw", h.withdrawOffer)
	r.Get("/applications/{app_id}/offers/{offer_id}/audit", h.offerAudit)
	r.Get("/applications/{app_id}/offers/{offer_id}/document", h.offerDocument)
}

func (h *Handler) registerOfferCompanyRoutes(r chi.Router) {
	r.Get("/offer-templates", h.listOfferTemplates)
	r.Post("/offer-templates", h.createOfferTemplate)
	r.Put("/offer-templates/{template_id}", h.updateOfferTemplate)
	r.Delete("/offer-templates/{template_id}", h.deleteOfferTemplate)
}

// RegisterOfferPublicRoutes mounts the routes a candidate reaches from the link in their email. r is the router of
// /public/offers. They need no sign-in: the token in the path is the credential.
func (h *Handler) RegisterOfferPublicRoutes(r chi.Router) {
	r.Get("/{token}", h.publicOffer)
	r.Post("/{token}/sign", h.signOffer)
	r.Post("/{token}/decline", h.declineOffer)
	r.Get("/{token}/document", h.publicOfferDocument)
}

func offerID(r *http.Request) string { return chi.URLParam(r, "offer_id") }

// OfferRequest makes an offer.
type OfferRequest struct {
	// TemplateID fills the letter from an offer template when body is left out.
	TemplateID string `json:"template_id,omitempty"`
	// Title defaults to "Offer of employment: {{job_title}}".
	Title string `json:"title,omitempty"`
	// Body is the letter. A draft can be without one. Placeholders: {{candidate_name}} (or {{full_name}}), {{job_title}},
	// {{company}} (or {{company_name}}), {{sender_name}}, {{start_date}}, {{compensation}}. {{contract_type}} and
	// {{company_address}} are kept as they are, and have to be filled in before it is sent.
	Body         string `json:"body,omitempty"`
	Compensation string `json:"compensation,omitempty"`
	// StartDate is YYYY-MM-DD.
	StartDate string `json:"start_date,omitempty"`
	// Details are the terms as they were entered. compensation and start_date follow them when left out.
	Details *applications.OfferDetails `json:"details,omitempty"`
	// Document is the contract. Its body is the letter, whatever body says.
	Document *applications.OfferDocument `json:"document,omitempty"`
	// CollaboratorIDs are people of the company who work on the offer (at most 20). It gives them no access.
	CollaboratorIDs []string `json:"collaborator_ids,omitempty"`
	// Send sends the offer to the candidate straight away.
	Send bool `json:"send,omitempty"`
	// ExpiresInDays is how long the link works: 7 by default, 30 at most.
	ExpiresInDays int `json:"expires_in_days,omitempty"`
}

// OfferPatchRequest changes a draft; a field left out stays.
type OfferPatchRequest struct {
	Title        *string `json:"title,omitempty"`
	Body         *string `json:"body,omitempty"`
	Compensation *string `json:"compensation,omitempty"`
	StartDate    *string `json:"start_date,omitempty"`
	// Details replace all the terms.
	Details *applications.OfferDetails `json:"details,omitempty"`
	// Document replaces the contract, and with it the letter; null takes it off.
	Document DocumentChange `json:"document,omitempty" swaggertype:"object"`
	// CollaboratorIDs replace the people working on the offer.
	CollaboratorIDs *[]string `json:"collaborator_ids,omitempty"`
}

// DocumentChange tells a contract that is left out from one that is null.
type DocumentChange struct {
	Given    bool
	Document *applications.OfferDocument
}

// UnmarshalJSON implements json.Unmarshaler. It is only called for a field that is there.
func (d *DocumentChange) UnmarshalJSON(raw []byte) error {
	d.Given = true
	return decodeStrict(raw, &d.Document)
}

// OfferSendRequest sends an offer.
type OfferSendRequest struct {
	ExpiresInDays int `json:"expires_in_days,omitempty"`
	// Email is the message that carries the link, in place of the standard one. Besides the placeholders of any email it
	// has {{offer_link}} and {{offer_deadline}}. The offer's address by its id (/offers/{offer_id}) becomes the link too,
	// and an email with neither gets the link at its end. It cannot be scheduled.
	Email *MessageRequest `json:"email,omitempty"`
}

// OfferTemplateRequest saves an offer template.
type OfferTemplateRequest struct {
	Name string `json:"name"`
	Body string `json:"body"`
	// Visibility is me or everyone (the default). Only the person who made a template can set it to me.
	Visibility *string `json:"visibility,omitempty"`
}

func (t OfferTemplateRequest) input() applications.OfferTemplateInput {
	return applications.OfferTemplateInput{Name: t.Name, Body: t.Body, Visibility: t.Visibility}
}

// SignRequest is the candidate's signature.
type SignRequest struct {
	// FullName is typed by the candidate: it is their signature.
	FullName string `json:"full_name"`
	// Consent must be true: the candidate agrees to sign electronically (consent_text of the offer).
	Consent bool `json:"consent"`
	// Values are what they put in the contract's fields, by field id: words, a date (YYYY-MM-DD), true, or a signature
	// as the data URL of an SVG, PNG or JPEG image. Every field of theirs has to be filled in.
	Values map[string]string `json:"values,omitempty"`
}

// DeclineRequest turns an offer down.
type DeclineRequest struct {
	Reason string `json:"reason,omitempty"`
	// Message is what they want to say beside it.
	Message string `json:"message,omitempty"`
}

// listOffers godoc
//
//	@Summary		An application's offers
//	@Description	Newest first. An offer nobody answered by its expiry shows as expired. Seen by people who can see the job.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string	true	"Job id"
//	@Param			app_id	path		string	true	"Application id"
//	@Success		200		{object}	apphttp.OffersEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers [get]
func (h *Handler) listOffers(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	out, err := svc.Offers(r.Context(), c, jobID(r), appID(r))
	finish(w, r, http.StatusOK, out, err)
}

// createOffer godoc
//
//	@Summary		Make an offer
//	@Description	Saves a draft, or sends it with `send`. A draft can be saved before it has a letter or a contract. The candidate must be in review. One live offer per application. The letter is filled in from placeholders when it is saved and is fixed once sent. The candidate gets an email with a single-use link that works until the offer expires; signing it hires the candidate.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string					true	"Job id"
//	@Param			app_id	path		string					true	"Application id"
//	@Param			body	body		apphttp.OfferRequest	true	"Offer"
//	@Success		201		{object}	apphttp.OfferEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		409		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers [post]
func (h *Handler) createOffer(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req OfferRequest
	if !decodeBody(w, r, &req) {
		return
	}
	out, err := svc.CreateOffer(r.Context(), c, jobID(r), appID(r), applications.OfferInput{TemplateID: req.TemplateID, Title: req.Title,
		Body: req.Body, Compensation: req.Compensation, StartDate: req.StartDate, Send: req.Send, ExpiresInDays: req.ExpiresInDays,
		Details: req.Details, Document: req.Document, CollaboratorIDs: req.CollaboratorIDs}, h.inCompany(r, c))
	finish(w, r, http.StatusCreated, out, err)
}

// updateOffer godoc
//
//	@Summary		Change a draft offer
//	@Description	Only a draft: a sent offer is fixed, so withdraw it and make a new one.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id			path		string						true	"Job id"
//	@Param			app_id		path		string						true	"Application id"
//	@Param			offer_id	path		string						true	"Offer id"
//	@Param			body		body		apphttp.OfferPatchRequest	true	"Changes"
//	@Success		200			{object}	apphttp.OfferEnvelope
//	@Failure		400			{object}	apidoc.ErrorEnvelope
//	@Failure		403			{object}	apidoc.ErrorEnvelope
//	@Failure		404			{object}	apidoc.ErrorEnvelope
//	@Failure		409			{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id} [patch]
func (h *Handler) updateOffer(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req OfferPatchRequest
	if !decodeBody(w, r, &req) {
		return
	}
	out, err := svc.UpdateOffer(r.Context(), c, jobID(r), appID(r), offerID(r), applications.OfferPatch{Title: req.Title, Body: req.Body,
		Compensation: req.Compensation, StartDate: req.StartDate, Details: req.Details, Document: req.Document.Document,
		ClearDocument: req.Document.Given && req.Document.Document == nil, CollaboratorIDs: req.CollaboratorIDs}, h.inCompany(r, c))
	finish(w, r, http.StatusOK, out, err)
}

// deleteOffer godoc
//
//	@Summary		Throw a draft offer away
//	@Description	Only a draft: an offer that was sent is withdrawn, and kept.
//	@Tags			jobs
//	@Security		SessionCookie
//	@Param			id			path	string	true	"Job id"
//	@Param			app_id		path	string	true	"Application id"
//	@Param			offer_id	path	string	true	"Offer id"
//	@Success		204
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id} [delete]
func (h *Handler) deleteOffer(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	if err := svc.DeleteDraft(r.Context(), c, jobID(r), appID(r), offerID(r)); err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// uploadOfferFile godoc
//
//	@Summary		Upload a contract
//	@Description	Multipart form with one `file` part: a PDF or a Word file (.docx, .dotx), up to 10 MB and 100 pages. A Word file is made into a PDF, and `url` is always the PDF. The file has to pass a malware scan. It is on the offer once the offer is saved with it as `document.file`. Only for a draft, which takes 20 files at most.
//	@Tags			jobs
//	@Accept			mpfd
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id			path		string	true	"Job id"
//	@Param			app_id		path		string	true	"Application id"
//	@Param			offer_id	path		string	true	"Offer id"
//	@Param			file		formData	file	true	"The contract"
//	@Success		201			{object}	apphttp.ContractFileEnvelope
//	@Failure		400			{object}	apidoc.ErrorEnvelope
//	@Failure		403			{object}	apidoc.ErrorEnvelope
//	@Failure		404			{object}	apidoc.ErrorEnvelope
//	@Failure		409			{object}	apidoc.ErrorEnvelope
//	@Failure		413			{object}	apidoc.ErrorEnvelope
//	@Failure		503			{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id}/file [post]
func (h *Handler) uploadOfferFile(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	name, data, ok := readUpload(w, r, applications.MaxContractFileBytes)
	if !ok {
		return
	}
	out, err := svc.UploadOfferFile(r.Context(), c, jobID(r), appID(r), offerID(r), name, data)
	finish(w, r, http.StatusCreated, out, err)
}

// sendOffer godoc
//
//	@Summary		Send an offer
//	@Description	Sends a draft, or sends an unanswered offer again: the new email carries a new link and the earlier link stops working. An offer with a contract goes with its PDF attached (Offer-letter.pdf), besides the files in `attachment_ids`. A contract from an uploaded file cannot be sent yet.
//	@Tags			jobs
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id			path		string						true	"Job id"
//	@Param			app_id		path		string						true	"Application id"
//	@Param			offer_id	path		string						true	"Offer id"
//	@Param			body		body		apphttp.OfferSendRequest	false	"Options"
//	@Success		200			{object}	apphttp.OfferEnvelope
//	@Failure		400			{object}	apidoc.ErrorEnvelope
//	@Failure		403			{object}	apidoc.ErrorEnvelope
//	@Failure		404			{object}	apidoc.ErrorEnvelope
//	@Failure		409			{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id}/send [post]
func (h *Handler) sendOffer(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req OfferSendRequest
	if r.ContentLength != 0 && !decodeBody(w, r, &req) {
		return
	}
	out, err := svc.SendOffer(r.Context(), c, jobID(r), appID(r), offerID(r), applications.OfferSend{ExpiresInDays: req.ExpiresInDays, Email: req.Email.input()})
	finish(w, r, http.StatusOK, out, err)
}

// withdrawOffer godoc
//
//	@Summary		Withdraw an offer
//	@Description	Takes back an offer that is not signed, declined or expired. Its link stops working at once.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id			path	string	true	"Job id"
//	@Param			app_id		path	string	true	"Application id"
//	@Param			offer_id	path	string	true	"Offer id"
//	@Success		204
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id}/withdraw [post]
func (h *Handler) withdrawOffer(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	if err := svc.WithdrawOffer(r.Context(), c, jobID(r), appID(r), offerID(r)); err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// offerAudit godoc
//
//	@Summary		An offer's audit trail
//	@Description	Created, sent, viewed, signed, declined, expired and withdrawn, with the time, IP address and browser of whoever acted. Oldest first.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id			path		string	true	"Job id"
//	@Param			app_id		path		string	true	"Application id"
//	@Param			offer_id	path		string	true	"Offer id"
//	@Success		200			{object}	apphttp.OfferEventsEnvelope
//	@Failure		404			{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id}/audit [get]
func (h *Handler) offerAudit(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	out, err := svc.OfferAudit(r.Context(), c, jobID(r), appID(r), offerID(r))
	finish(w, r, http.StatusOK, out, err)
}

// offerDocument godoc
//
//	@Summary		An offer as a PDF
//	@Description	A short-lived link. Of a signed offer: the contract, the signature and the audit trail. Of any other: the contract as it is now, with its fields in place; 404 while it has none.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id			path		string	true	"Job id"
//	@Param			app_id		path		string	true	"Application id"
//	@Param			offer_id	path		string	true	"Offer id"
//	@Success		200			{object}	apphttp.FileLinkEnvelope
//	@Failure		404			{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/offers/{offer_id}/document [get]
func (h *Handler) offerDocument(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	out, err := svc.OfferDocument(r.Context(), c, jobID(r), appID(r), offerID(r))
	finish(w, r, http.StatusOK, out, err)
}

// listOfferTemplates godoc
//
//	@Summary		Offer templates
//	@Description	The team's reusable offer letters, and the caller's own private ones, with who made each and how many offers made from it were sent.
//	@Tags			hiring
//	@Produce		json
//	@Security		SessionCookie
//	@Success		200	{object}	apphttp.OfferTemplatesEnvelope
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Router			/hiring/offer-templates [get]
func (h *Handler) listOfferTemplates(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	out, err := svc.OfferTemplates(r.Context(), c)
	finish(w, r, http.StatusOK, out, err)
}

// createOfferTemplate godoc
//
//	@Summary		Add an offer template
//	@Description	Needs job.manage_any. Placeholders: {{candidate_name}}, {{job_title}}, {{company}}, {{sender_name}}, {{start_date}}, {{compensation}}. At most 30.
//	@Tags			hiring
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			body	body		apphttp.OfferTemplateRequest	true	"Template"
//	@Success		201		{object}	apphttp.OfferTemplateEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		409		{object}	apidoc.ErrorEnvelope
//	@Router			/hiring/offer-templates [post]
func (h *Handler) createOfferTemplate(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req OfferTemplateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	out, err := svc.CreateOfferTemplate(r.Context(), c, req.input())
	finish(w, r, http.StatusCreated, out, err)
}

// updateOfferTemplate godoc
//
//	@Summary		Change an offer template
//	@Description	Needs job.manage_any. Offers already made keep their text.
//	@Tags			hiring
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie
//	@Param			template_id	path		string							true	"Template id"
//	@Param			body		body		apphttp.OfferTemplateRequest	true	"Template"
//	@Success		200			{object}	apphttp.OfferTemplateEnvelope
//	@Failure		400			{object}	apidoc.ErrorEnvelope
//	@Failure		403			{object}	apidoc.ErrorEnvelope
//	@Failure		404			{object}	apidoc.ErrorEnvelope
//	@Failure		409			{object}	apidoc.ErrorEnvelope
//	@Router			/hiring/offer-templates/{template_id} [put]
func (h *Handler) updateOfferTemplate(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req OfferTemplateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	out, err := svc.UpdateOfferTemplate(r.Context(), c, chi.URLParam(r, "template_id"), req.input())
	finish(w, r, http.StatusOK, out, err)
}

// deleteOfferTemplate godoc
//
//	@Summary		Delete an offer template
//	@Description	Needs job.manage_any. Offers already made keep their text.
//	@Tags			hiring
//	@Security		SessionCookie
//	@Param			template_id	path	string	true	"Template id"
//	@Success		204
//	@Failure		403	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Router			/hiring/offer-templates/{template_id} [delete]
func (h *Handler) deleteOfferTemplate(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	if err := svc.DeleteOfferTemplate(r.Context(), c, chi.URLParam(r, "template_id")); err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the candidate's side ----

// offerScope resolves the token of a public offer link into the regional service, the company and the hash of the
// secret. Anything wrong with the token answers 404, so a link cannot be probed.
func (h *Handler) offerScope(w http.ResponseWriter, r *http.Request) (svc *applications.Service, tenantID, hash string, ok bool) {
	noStore(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	reg, tenant, hash, valid := applications.ParseOfferToken(chi.URLParam(r, "token"))
	if !valid || h.Applications == nil {
		response.Error(w, r, apperror.New(apperror.CodeNotFound, "this link is not valid"))
		return nil, "", "", false
	}
	svc, err := h.Applications(region.Region(reg))
	if err != nil || svc == nil {
		response.Error(w, r, apperror.New(apperror.CodeNotFound, "this link is not valid"))
		return nil, "", "", false
	}
	if tenant == "" {
		if tenant, err = svc.OfferTenant(r.Context(), hash); err != nil {
			response.Error(w, r, apperror.New(apperror.CodeNotFound, "this link is not valid"))
			return nil, "", "", false
		}
	}
	return svc, tenant, hash, true
}

func requestMeta(r *http.Request) applications.Meta {
	ua := r.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	return applications.Meta{IP: clientIP(r), UserAgent: ua}
}

// publicOffer godoc
//
//	@Summary		Read an offer
//	@Description	The offer behind the link in the candidate's email. No sign-in: the token in the link is the credential. Opening it is recorded as a view. `can_respond` says whether it can still be signed or declined. `document` is the contract with its fields.
//	@Tags			offers
//	@Produce		json
//	@Param			token	path		string	true	"Token from the link"
//	@Success		200		{object}	apphttp.PublicOfferEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/public/offers/{token} [get]
func (h *Handler) publicOffer(w http.ResponseWriter, r *http.Request) {
	svc, tenant, hash, ok := h.offerScope(w, r)
	if !ok {
		return
	}
	out, err := svc.ViewOffer(r.Context(), tenant, hash, requestMeta(r))
	finish(w, r, http.StatusOK, out, err)
}

// signOffer godoc
//
//	@Summary		Sign an offer
//	@Description	The candidate types their full name and agrees to sign electronically. The time is the server's. The offer's terms are fixed; the signature, the hash of the letter, the consent, the IP address and the browser go into the audit trail, a signed PDF is made, and the candidate is hired. `values` are what they put in the contract's fields. Signing works once; the link still shows the offer and gives the signed PDF for a day.
//	@Tags			offers
//	@Accept			json
//	@Produce		json
//	@Param			token	path		string				true	"Token from the link"
//	@Param			body	body		apphttp.SignRequest	true	"Signature"
//	@Success		200		{object}	apphttp.PublicOfferEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Failure		409		{object}	apidoc.ErrorEnvelope
//	@Router			/public/offers/{token}/sign [post]
func (h *Handler) signOffer(w http.ResponseWriter, r *http.Request) {
	svc, tenant, hash, ok := h.offerScope(w, r)
	if !ok {
		return
	}
	// Nobody without an open offer gets to send a large body.
	if err := svc.CanAnswer(r.Context(), tenant, hash); err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	var req SignRequest
	allowUpload(w)
	raw, ok := readUpTo(w, r, MaxSignBytes)
	if !ok {
		return
	}
	if err := decodeStrict(raw, &req); err != nil {
		response.Error(w, r, apperror.InvalidBody(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), signTime)
	defer cancel()
	out, err := svc.SignOffer(ctx, tenant, hash, applications.SignInput{FullName: req.FullName, Consent: req.Consent, Values: req.Values}, requestMeta(r))
	finish(w, r, http.StatusOK, out, err)
}

// declineOffer godoc
//
//	@Summary		Decline an offer
//	@Description	The candidate says no, with an optional reason and message the company can read. The link works once.
//	@Tags			offers
//	@Accept			json
//	@Produce		json
//	@Param			token	path	string					true	"Token from the link"
//	@Param			body	body	apphttp.DeclineRequest	false	"Reason"
//	@Success		204
//	@Failure		400	{object}	apidoc.ErrorEnvelope
//	@Failure		404	{object}	apidoc.ErrorEnvelope
//	@Failure		409	{object}	apidoc.ErrorEnvelope
//	@Router			/public/offers/{token}/decline [post]
func (h *Handler) declineOffer(w http.ResponseWriter, r *http.Request) {
	svc, tenant, hash, ok := h.offerScope(w, r)
	if !ok {
		return
	}
	var req DeclineRequest
	if r.ContentLength != 0 && !decodeBody(w, r, &req) {
		return
	}
	if err := svc.DeclineOffer(r.Context(), tenant, hash, req.Reason, req.Message, requestMeta(r)); err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// publicOfferDocument godoc
//
//	@Summary		The offer as a PDF
//	@Description	A short-lived link to the contract to read before signing, and to the signed PDF for a day after.
//	@Tags			offers
//	@Produce		json
//	@Param			token	path		string	true	"Token from the link"
//	@Success		200		{object}	apphttp.FileLinkEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/public/offers/{token}/document [get]
func (h *Handler) publicOfferDocument(w http.ResponseWriter, r *http.Request) {
	svc, tenant, hash, ok := h.offerScope(w, r)
	if !ok {
		return
	}
	out, err := svc.PublicOfferDocument(r.Context(), tenant, hash)
	finish(w, r, http.StatusOK, out, err)
}
