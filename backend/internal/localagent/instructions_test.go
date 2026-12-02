package localagent

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders"
)

func TestHandoffContextIsIndependentOfStandingInstructions(t *testing.T) {
	note := domain.ProviderHandoffHeading + domain.HandoffNotePrefix + ">\nPrevious conversation.\n</ao-handoff-request>"
	combined := "Full standing instructions.\n\n" + note
	if got := standingInstructions(localproviders.InstructionsNone, combined, ""); got != note {
		t.Fatalf("none instructions = %q", got)
	}
	if got := standingInstructions(localproviders.InstructionsStandard, combined, ""); got != combined {
		t.Fatalf("standard instructions = %q", got)
	}
	if got := standingInstructions(localproviders.InstructionsCompact, combined, ""); !strings.Contains(got, note) || strings.Contains(got, "Full standing instructions.") {
		t.Fatalf("compact instructions = %q", got)
	}
}
