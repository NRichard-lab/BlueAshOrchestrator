package cli

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/brand"
)

// brandAs points the product name at another profile for one test, the way a
// stamped build does, and restores it afterwards.
func brandAs(t *testing.T, name string) {
	t.Helper()
	original := brand.VisibleName
	t.Cleanup(func() { brand.VisibleName = original })
	brand.VisibleName = name
}

// Everything the agent reads from a tool definition carries this product's
// name: the tool's own description, its title, and each input property's
// description. The tables are written with upstream's wording, so without the
// rewrite on the way out an agent would be told to use "the Orchestrator
// desktop app" in a build that ships as something else.
func TestBrandedToolsRewritesEveryDescriptionTheAgentReads(t *testing.T) {
	brandAs(t, "Blue Ash AI")

	branded := brandedTools([]map[string]any{{
		"name":        "html_preview",
		"title":       "Preview in Orchestrator",
		"description": "Load an HTML page in the Orchestrator desktop app.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"height": map[string]any{
					"type":        "integer",
					"description": "Orchestrator measures the page at this width.",
				},
			},
		},
	}})

	if len(branded) != 1 {
		t.Fatalf("tools = %d, want 1", len(branded))
	}
	tool := branded[0]
	if got := tool["description"]; got != "Load an HTML page in the Blue Ash AI desktop app." {
		t.Errorf("description = %q", got)
	}
	if got := tool["title"]; got != "Preview in Blue Ash AI" {
		t.Errorf("title = %q", got)
	}
	// The name is an identifier the agent calls, not prose: it stays.
	if got := tool["name"]; got != "html_preview" {
		t.Errorf("name = %q, want the identifier untouched", got)
	}
	schema, _ := tool["inputSchema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	height, _ := properties["height"].(map[string]any)
	if got := height["description"]; got != "Blue Ash AI measures the page at this width." {
		t.Errorf("nested property description = %q", got)
	}
	if got := height["type"]; got != "integer" {
		t.Errorf("nested type = %q, want it carried over untouched", got)
	}
}

// The tool tables are package-level and shared across every request, so
// branding one response must not edit them for the next.
func TestBrandedToolsLeavesTheSharedTableAlone(t *testing.T) {
	brandAs(t, "Blue Ash AI")

	nested := map[string]any{"description": "Orchestrator measures the page."}
	original := map[string]any{
		"description": "Load a page in the Orchestrator desktop app.",
		"inputSchema": map[string]any{"properties": nested},
	}

	_ = brandedTools([]map[string]any{original})

	if got := original["description"]; got != "Load a page in the Orchestrator desktop app." {
		t.Errorf("source table was edited: %q", got)
	}
	if got := nested["description"]; got != "Orchestrator measures the page." {
		t.Errorf("nested source map was edited: %q", got)
	}
}

// An unstamped build is upstream, and must read exactly as it always did.
func TestBrandedToolsLeavesUpstreamUntouched(t *testing.T) {
	brandAs(t, "Orchestrator")

	branded := brandedTools([]map[string]any{{
		"description": "Load an HTML page in the Orchestrator desktop app.",
	}})
	if got := branded[0]["description"]; got != "Load an HTML page in the Orchestrator desktop app." {
		t.Errorf("description = %q", got)
	}
}

// The real table is what ships; none of it may keep the upstream name in a
// stamped build. This catches a new tool whose description was written without
// a thought for branding.
func TestShippedToolTableCarriesNoUpstreamNameWhenStamped(t *testing.T) {
	brandAs(t, "Blue Ash AI")

	for _, tool := range brandedTools(mcpTools) {
		for _, key := range []string{"description", "title"} {
			text, _ := tool[key].(string)
			if text == "" {
				continue
			}
			if containsUpstreamName(text) {
				t.Errorf("tool %v %s still names upstream: %q", tool["name"], key, text)
			}
		}
	}
}

// containsUpstreamName reports the capitalized product word standing alone,
// the same shape brand.Text rewrites. "Orchestrator Cloud" is upstream's own
// service and is deliberately kept, so it does not count.
func containsUpstreamName(text string) bool {
	const name = "Orchestrator"
	for i := 0; i+len(name) <= len(text); i++ {
		if text[i:i+len(name)] != name {
			continue
		}
		if i > 0 && isWordChar(text[i-1]) {
			continue
		}
		rest := text[i+len(name):]
		if rest != "" && isWordChar(rest[0]) {
			continue
		}
		if len(rest) >= len(" Cloud") && rest[:len(" Cloud")] == " Cloud" {
			continue
		}
		return true
	}
	return false
}

func isWordChar(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}
