package apphttp

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strings"
	"time"

	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/pkg/response"
)

var _ = apidoc.ErrorEnvelope{}

// ExportApplicationsRequest chooses the applications to export.
type ExportApplicationsRequest struct {
	ApplicationIDs []string `json:"application_ids"`
	// Format is csv (the default) or json.
	Format string `json:"format,omitempty"`
}

// exportApplications godoc
//
//	@Summary		Export applications as CSV or JSON
//	@Description	Name, email, stage, country and application date of up to 5000 applications of the job, in the order of the ids. No answers, files, notes or decisions. Ids that are not on the job are left out. CSV is the default; format=json returns the same rows in the usual envelope. Needs job.export. Every export is recorded in the job's audit log with who made it and which applications it held.
//	@Tags			jobs
//	@Accept			json
//	@Produce		text/csv,json
//	@Security		SessionCookie
//	@Param			id		path		string								true	"Job id"
//	@Param			body	body		apphttp.ExportApplicationsRequest	true	"Applications and format"
//	@Success		200		{string}	string	"CSV"
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		403		{object}	apidoc.ErrorEnvelope
//	@Failure		404		{object}	apidoc.ErrorEnvelope
//	@Router			/jobs/{id}/applications/export [post]
func (h *Handler) exportApplications(w http.ResponseWriter, r *http.Request) {
	svc, c, ok := h.appScope(w, r)
	if !ok {
		return
	}
	var req ExportApplicationsRequest
	if !decodeBody(w, r, &req) {
		return
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	rows, err := svc.Export(r.Context(), c, jobID(r), req.ApplicationIDs, format)
	if err != nil {
		response.Error(w, r, applicationsError(err))
		return
	}
	noStore(w)
	if format == applications.FormatJSON {
		response.Success(w, r, http.StatusOK, rows)
		return
	}
	// Built before anything is sent, so a failure is an error and not half a file.
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	records := make([][]string, 0, len(rows)+1)
	records = append(records, []string{"Name", "Email", "Stage", "Country", "Applied on"})
	for _, a := range rows {
		records = append(records, []string{
			csvSafe(a.Name), csvSafe(a.Email), csvSafe(a.Stage), csvSafe(a.Country), a.SubmittedAt.UTC().Format(time.DateOnly),
		})
	}
	if err = cw.WriteAll(records); err != nil {
		response.Error(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="candidates.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// csvSafe stops a cell from being read as a formula when the file is opened in a spreadsheet. Candidates write their
// own names, so one that starts with =, +, - or @, also after spaces, gets an apostrophe in front.
func csvSafe(s string) string {
	if t := strings.TrimSpace(s); t != "" && strings.ContainsRune("=+-@", rune(t[0])) {
		return "'" + s
	}
	return s
}
