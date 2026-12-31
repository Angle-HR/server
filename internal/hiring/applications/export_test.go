package applications

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/rbac"
)

func TestExportNeedsThePermissionAndTheJob(t *testing.T) {
	ctx := context.Background()
	svc, st := newSvc(t, "")

	// Seeing the job, managing it or having created it is not enough.
	for _, c := range []Caller{caller(other, rbac.JobViewAll, rbac.JobManageAny), caller(owner, rbac.JobViewAssigned)} {
		if _, err := svc.Export(ctx, c, job, []string{app}, FormatCSV); !isCode(err, apperror.CodeForbidden) {
			t.Fatalf("without job.export: %v", err)
		}
	}
	// The permission does not open a job the caller cannot see.
	if _, err := svc.Export(ctx, caller(other, rbac.JobExport), job, []string{app}, FormatCSV); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a job the caller cannot see: %v", err)
	}
	if len(st.exports) != 0 {
		t.Fatalf("a refused export reached the store: %+v", st.exports)
	}
	if _, err := svc.Export(ctx, caller(other, rbac.JobViewAll, rbac.JobExport), job, []string{app}, FormatCSV); err != nil {
		t.Fatalf("with job.export: %v", err)
	}
}

func TestExportChecksWhatItIsAsked(t *testing.T) {
	ctx := context.Background()
	svc, st := newSvc(t, "")
	c := caller(owner, rbac.JobViewAll, rbac.JobExport)
	for name, in := range map[string]struct {
		ids    []string
		format string
	}{
		"nobody":     {nil, FormatCSV},
		"too many":   {make([]string, MaxExport+1), FormatCSV},
		"bad id":     {[]string{app, "nope"}, FormatCSV},
		"bad format": {[]string{app}, "xlsx"},
	} {
		if _, err := svc.Export(ctx, c, job, in.ids, in.format); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(st.exports) != 0 {
		t.Fatalf("an invalid export reached the store: %+v", st.exports)
	}
	// Repeated ids count once, however they are written, the order is kept, and the store is told who asked and for what.
	lettered := "abcdefab-cdef-4abc-8def-abcdefabcdef"
	if _, err := svc.Export(ctx, c, job, []string{lettered, app, strings.ToUpper(lettered)}, ""); err != nil {
		t.Fatal(err)
	}
	want := []ExportInput{{JobID: job, ActorID: owner, AppIDs: []string{lettered, app}, Format: FormatCSV}}
	if !reflect.DeepEqual(st.exports, want) {
		t.Fatalf("got %+v want %+v", st.exports, want)
	}
}
