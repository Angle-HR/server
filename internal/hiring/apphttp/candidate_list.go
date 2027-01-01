package apphttp

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/response"
)

var _ = apidoc.ErrorEnvelope{}

// CandidatePageEnvelope is one page of the company's candidates.
type CandidatePageEnvelope struct {
	Data applications.CandidatePage `json:"data"`
}

// listCandidates godoc
//
//	@Summary		List the company's candidates
//	@Description	Everyone who applied to a job the caller can see, one row per person (one email address). Applications of jobs the caller cannot see are left out of rows, counts, search, other_applications and other_jobs. A person is under active with at least one open application, under hired with none open and one hired, and under disqualified otherwise. interview lists the people in active with an open application in an interview stage. All filters must match the same application: the row shows the newest match, and under all an open one before a hired one before any other. Within a filter any value matches. counts and options come with the first page only and do not change with search or filters.
//	@Tags			hiring
//	@Produce		json
//	@Security		SessionCookie
//	@Param			tab				query		string		false	"active (default), interview, hired, disqualified or all"	Enums(active, interview, hired, disqualified, all)
//	@Param			q				query		string		false	"Search by name or email"
//	@Param			job				query		[]string	false	"Only these job ids"		collectionFormat(multi)
//	@Param			stage			query		[]string	false	"Only these stage names"	collectionFormat(multi)
//	@Param			source			query		[]string	false	"Only these sources"		collectionFormat(multi)
//	@Param			applied_from	query		string		false	"Only applications submitted at or after this time (RFC 3339)"
//	@Param			opened			query		bool		false	"true: only applications someone on the team has opened; false: only those nobody has"
//	@Param			followed		query		bool		false	"true: only applications the caller follows"
//	@Param			tag				query		[]string	false	"Only applications with any of these tag ids"	collectionFormat(multi)
//	@Param			application		query		[]string	false	"Only these application ids"	collectionFormat(multi)
//	@Param			sort			query		string		false	"newest (default), oldest or name"	Enums(newest, oldest, name)
//	@Param			cursor			query		string		false	"next_cursor of the previous page, with the same sort"
//	@Param			limit			query		int			false	"Page size (25 by default, 100 at most)"
//	@Success		200				{object}	apphttp.CandidatePageEnvelope
//	@Failure		400				{object}	apidoc.ErrorEnvelope
//	@Failure		403				{object}	apidoc.ErrorEnvelope
//	@Router			/hiring/candidates [get]
func (h *Handler) listCandidates(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	qs := r.URL.Query()
	q := applications.CandidateQuery{Tab: qs.Get("tab"), Sort: qs.Get("sort"), Query: qs.Get("q"), Cursor: qs.Get("cursor"),
		JobIDs: qs["job"], Stages: qs["stage"], Sources: qs["source"], TagIDs: qs["tag"], ApplicationIDs: qs["application"]}
	for name, set := range map[string]func(bool){
		"opened":   func(v bool) { q.Opened = &v },
		"followed": func(v bool) { q.Followed = v },
	} {
		switch raw := qs.Get(name); raw {
		case "":
		case "true", "false":
			set(raw == "true")
		default:
			response.Error(w, r, apperror.New(apperror.CodeValidationError, name+" must be true or false"))
			return
		}
	}
	if raw := strings.TrimSpace(qs.Get("applied_from")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			response.Error(w, r, apperror.New(apperror.CodeValidationError, "applied_from must be an RFC 3339 time"))
			return
		}
		q.AppliedFrom = t
	}
	if raw := qs.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			response.Error(w, r, apperror.New(apperror.CodeValidationError, "limit must be a positive number"))
			return
		}
		q.Limit = n
	}
	page, err := svc.ListCandidates(r.Context(), c, q)
	finish(w, r, http.StatusOK, page, err)
}

// PersonApplicationsEnvelope lists applications of one person.
type PersonApplicationsEnvelope struct {
	Data []applications.PersonApplication `json:"data"`
}

// otherApplications godoc
//
//	@Summary		List a candidate's other applications
//	@Description	The applications the same person (one email address) made to other jobs the caller can see: open ones first, then the newest. Applications of jobs the caller cannot see are left out. Opens nothing and records no review.
//	@Tags			jobs
//	@Produce		json
//	@Security		SessionCookie
//	@Param			id		path		string	true	"Job id"
//	@Param			app_id	path		string	true	"Application id"
//	@Success		200		{object}	apphttp.PersonApplicationsEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/{app_id}/others [get]
func (h *Handler) otherApplications(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	list, err := svc.OtherApplications(r.Context(), c, jobID(r), appID(r))
	finish(w, r, http.StatusOK, list, err)
}
