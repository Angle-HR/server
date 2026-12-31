package applications

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

// MaxExport is the most applications one export may hold, as for jobs.
const MaxExport = 5000

// Export formats.
const (
	FormatCSV  = "csv"
	FormatJSON = "json"
)

// ExportRow is one candidate in an export. It holds only what the list shows about who applied: no answers, files,
// notes, tags, flags or decisions.
type ExportRow struct {
	Name        string    `json:"name"`
	Email       string    `json:"email"`
	Stage       string    `json:"stage"`
	Country     string    `json:"country"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// ExportInput asks the store for the rows of an export and to record it.
type ExportInput struct {
	JobID, ActorID string
	AppIDs         []string // unique; the rows come back in this order
	Format         string
}

// Export returns the chosen applications of a job for a file, in the order asked for. It needs job.export on top of
// seeing the job. Ids that are not on the job are left out; when none is, the answer is ErrNotFound. Who exported
// whom is written to the audit log with the read, so nothing is handed out unrecorded.
func (s *Service) Export(ctx context.Context, c Caller, jobID string, ids []string, format string) ([]ExportRow, error) {
	if _, err := s.access(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !has(c, rbac.JobExport) {
		return nil, forbidden("you cannot export candidates")
	}
	if format == "" {
		format = FormatCSV
	}
	if format != FormatCSV && format != FormatJSON {
		return nil, invalid("format", "format must be csv or json")
	}
	if len(ids) == 0 || len(ids) > MaxExport {
		return nil, invalid("application_ids", fmt.Sprintf("choose between 1 and %d applications", MaxExport))
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !formschema.IsUUID(id) {
			return nil, invalid("application_ids", "invalid application id")
		}
		id = strings.ToLower(id) // one application, however its id is written
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return s.Store.Export(ctx, c.OrgID, ExportInput{JobID: jobID, ActorID: c.UserID, AppIDs: unique, Format: format})
}
