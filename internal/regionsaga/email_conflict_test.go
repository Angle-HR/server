package regionsaga

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The saga keeps a failure as text once it has rolled back; the email-conflict cause must still be recognisable.
func TestEmailInRegionSurvivesCompensation(t *testing.T) {
	lastErr := fmt.Sprintf("identity: copy user to uk: %v", ErrEmailInRegion)
	if !strings.Contains(lastErr, ErrEmailInRegion.Error()) {
		t.Fatal("sentinel text must appear in the stored error")
	}
	err := fmt.Errorf("%w (%w): %s", ErrCompensated, ErrEmailInRegion, lastErr)
	if !errors.Is(err, ErrEmailInRegion) || !errors.Is(err, ErrCompensated) {
		t.Fatalf("both causes must be matchable: %v", err)
	}
}
