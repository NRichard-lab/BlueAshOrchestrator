import { describe, expect, it } from "vitest";
import { productTextFor } from "../shared/brand-text";
import brands from "../shared/brands.json";

// The agent-browser diagnostics name this app ("not permitted by Orchestrator")
// and interpolate a tab id, a CDP method or a filesystem path. They are branded
// with productText's tag form, which rewrites only the literal parts, so a path
// that legitimately contains the upstream name is passed through untouched.
//
// That distinction is the reason these were not branded by wrapping the
// finished message, so it is worth pinning.
const branded = productTextFor(brands.blueashai as never);
const upstream = productTextFor(brands.legacy as never);

describe("agent-browser diagnostics", () => {
	it("brands the message and leaves the interpolated value alone", () => {
		const method = "Browser.close";
		expect(branded`CDP method is not permitted by Orchestrator: ${method}`).toBe(
			"CDP method is not permitted by Blue Ash AI: Browser.close",
		);
	});

	it("never rewrites a path that happens to carry the upstream name", () => {
		// The legacy product installs here, and this very message reports the
		// path it looked in. Rewriting it would send someone to a folder that
		// does not exist.
		const binaryPath = "/Applications/Agent Orchestrator.app/Contents/Resources/agent-browser";
		const message = branded`Orchestrator's browser automation component was not found at ${binaryPath}. Reinstall or rebuild the desktop app.`;

		expect(message).toContain("Blue Ash AI's browser automation component");
		expect(message).toContain(binaryPath);
		expect(message).not.toContain("Agent Blue Ash AI.app");
	});

	it("leaves a tab id that contains the word alone", () => {
		const tabId = "Orchestrator-7";
		expect(branded`Browser automation could not target Orchestrator tab ${tabId}`).toBe(
			"Browser automation could not target Blue Ash AI tab Orchestrator-7",
		);
	});

	it("leaves an upstream build exactly as written", () => {
		const tabId = "tab-1";
		expect(upstream`Browser automation could not target Orchestrator tab ${tabId}`).toBe(
			"Browser automation could not target Orchestrator tab tab-1",
		);
	});
});
