package brand

import (
	"strconv"
	"strings"
)

// upstreamName is the product name as written in this source tree.
const upstreamName = "Orchestrator"

// kept are upstream's own service names: the product name followed by one of these stays as written.
// The Browser Bridge is not among them: the extension is built and installed per product
// (frontend/scripts/build-browser-extension.mjs), so it carries this product's name.
var kept = []string{" Cloud", "-Cloud"}

// Text returns s with the product name rewritten for this build, so a message keeps upstream's
// wording in the source and reads correctly in either product:
//
//	brand.Text("the Orchestrator daemon is not running")
//	fmt.Errorf(brand.Text("could not create the Orchestrator data directory at %s: %w"), dir, err)
//
// Wrapping the format string and not the result keeps the arguments untouched, so a path or a
// session title that happens to contain the upstream name is passed through as it is.
//
// An unstamped build (plain `go build`, `go test`, the legacy product) returns s unchanged, so
// existing output and test expectations hold.
//
// Text is for prose a person reads. It is not for: the orchestrator *session* role, which keeps its
// name in both products; text addressed to an agent, which is branded where the prompt is built;
// identifiers such as a git author name, an app bundle path or a managed-file sentinel; and the
// names of upstream's own services (Orchestrator Cloud), which Text leaves alone wherever they
// appear.
//
// frontend/src/shared/brand-text.ts applies the same rules to the UI's strings; keep the two in step.
func Text(s string) string {
	if VisibleName == upstreamName || !strings.Contains(s, upstreamName) {
		return s
	}
	var b strings.Builder
	for rest := s; ; {
		at := strings.Index(rest, upstreamName)
		if at < 0 {
			b.WriteString(rest)
			return b.String()
		}
		end := at + len(upstreamName)
		after := rest[end:]
		// A trailing "s" is a plural or a German genitive; it stays after the new name.
		plural := strings.HasPrefix(after, "s")
		if plural {
			after = after[1:]
		}
		// Leave the word alone where it is part of a longer identifier (KindOrchestrator,
		// Orchestrator_x) or names one of upstream's own services.
		if at > 0 && isWordByte(rest[at-1]) || after != "" && isWordByte(after[0]) || startsWithAny(rest[end:], kept) {
			b.WriteString(rest[:end])
			rest = rest[end:]
			continue
		}
		lead := rest[:at]
		// "Orchestrator.inc" is upstream's display name: the whole token becomes the product name.
		after = strings.TrimPrefix(after, ".inc")
		// "Agent Orchestrator" is the old two-word name; "an Orchestrator" needs its article fixed.
		switch {
		case strings.HasSuffix(lead, "Agent "):
			lead = strings.TrimSuffix(lead, "Agent ")
		case strings.HasSuffix(lead, "an "):
			lead = strings.TrimSuffix(lead, "an ") + "a "
		case strings.HasSuffix(lead, "An "):
			lead = strings.TrimSuffix(lead, "An ") + "A "
		}
		b.WriteString(lead)
		b.WriteString(VisibleName)
		if plural {
			b.WriteString("s")
		}
		rest = after
	}
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func startsWithAny(s string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// roleTerms are the phrases where "Orchestrator" names the session role rather
// than the product. The role keeps its name in both products (an orchestrator
// session is an orchestrator session whoever ships it), so AgentText leaves
// these exactly as written while rewriting the product around them.
//
// Lowercase "orchestrator" needs no entry: Text only rewrites the capitalized
// word. Add a phrase here only when the capitalized word is the role.
var roleTerms = []string{
	// "Orchestrator Agent Role", "Orchestrator Agent Coordination": the agent
	// that holds the role, not the product that runs it.
	"Orchestrator Agent",
	// "Project-Specific Orchestrator Rules": rules for the role.
	"Orchestrator Rules",
	// The role in the plural: "Orchestrators must pass the target session".
	"Orchestrators",
}

// AgentText is Text for prose addressed to an agent, which names both the
// product and the orchestrator session role. The role's own phrases
// (roleTerms) are preserved; every other mention of the product is rewritten.
//
// Prompts are written with upstream's wording, so a section can be wrapped
// whole rather than split around the words that must not change:
//
//	return brand.AgentText(`## Orchestrator Agent Role
//
//	Use Orchestrator's native reviewer ...`)
//
// An unstamped build returns s unchanged, as Text does.
func AgentText(s string) string {
	if VisibleName == upstreamName || !strings.Contains(s, upstreamName) {
		return s
	}
	// A sentinel no prompt can contain, so restoring cannot hit real text.
	const mark = "\x00"
	held := make([]string, 0, len(roleTerms))
	for _, term := range roleTerms {
		if !strings.Contains(s, term) {
			continue
		}
		s = strings.ReplaceAll(s, term, mark+strconv.Itoa(len(held))+mark)
		held = append(held, term)
	}
	s = Text(s)
	for i, term := range held {
		s = strings.ReplaceAll(s, mark+strconv.Itoa(i)+mark, term)
	}
	return s
}
