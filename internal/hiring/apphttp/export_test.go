package apphttp

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/region"
	"github.com/Angle-HR/server/pkg/rbac"
)

// exporter is a caller who may export.
type exporter struct{ stubDirectory }

func (exporter) ResolveCaller(_ context.Context, userID string, _ region.Region) (applications.Caller, error) {
	return applications.Caller{UserID: userID, OrgID: "11111111-1111-4111-8111-111111111111",
		Perms: rbac.NewSet(rbac.ApplicationView, rbac.ApplicationStageChange, rbac.JobViewAll, rbac.JobExport)}, nil
}

func (s *stubAppStore) Export(context.Context, string, applications.ExportInput) ([]applications.ExportRow, error) {
	at := time.Date(2026, 12, 30, 23, 59, 0, 0, time.UTC)
	return []applications.ExportRow{
		{Name: "Ada, Lovelace", Email: "ada@example.test", Stage: "Applied", Country: "GB", SubmittedAt: at},
		{Name: " =HYPERLINK(1)", Email: "bob@example.test", Stage: "", Country: "IE", SubmittedAt: at},
	}, nil
}

func TestExportApplications(t *testing.T) {
	path := "/jobs/" + tJob + "/applications/export"
	h := appRouter(appHandler(exporter{}, &stubAppStore{}))

	rec := do(h, http.MethodPost, path, `{"application_ids":["`+tApp+`"]}`)
	want := "Name,Email,Stage,Country,Applied on\n" +
		"\"Ada, Lovelace\",ada@example.test,Applied,GB,2026-12-30\n" +
		"' =HYPERLINK(1),bob@example.test,,IE,2026-12-30\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("csv: %d %q", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "candidates.csv") {
		t.Fatalf("csv headers: %v", rec.Header())
	}

	rec = do(h, http.MethodPost, path, `{"application_ids":["`+tApp+`"],"format":"json"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":[{"name":"Ada, Lovelace"`) {
		t.Fatalf("json: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, http.MethodPost, path, `{"application_ids":[]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("nobody chosen: %d %s", rec.Code, rec.Body)
	}
	// The usual stub caller manages jobs but does not hold job.export.
	h = appRouter(appHandler(stubDirectory{}, &stubAppStore{}))
	if rec = do(h, http.MethodPost, path, `{"application_ids":["`+tApp+`"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("without the permission: %d %s", rec.Code, rec.Body)
	}
}
