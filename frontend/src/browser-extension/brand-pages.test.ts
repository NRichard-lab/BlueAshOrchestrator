import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { productNamed } from "../../scripts/build-browser-extension.mjs";

// The consent dialog is the page a person reads before letting an agent drive
// their Chrome with their sign-ins. The extension is built and installed per
// brand (brand-text.ts: "the Browser Bridge extension is this product's own"),
// so these pages must carry the name of the product that installed them. They
// used to be copied verbatim while only the manifest was rewritten, so a Blue
// Ash AI build asked for consent on Orchestrator's behalf.
const PAGES = ["consent.html", "popup.html", "options.html"];
const pagesDir = path.resolve(__dirname, "pages");
const readPage = (file: string) => readFileSync(path.join(pagesDir, file), "utf8");

/** The capitalized product word standing alone, which is what gets rewritten. */
const UPSTREAM_NAME = /(?<![A-Za-z0-9_])Orchestrator(?![A-Za-z0-9_])/;

describe("browser extension pages carry the installing product's name", () => {
	it("leaves no upstream name on any page a person reads", () => {
		for (const file of PAGES) {
			const branded = productNamed(readPage(file), "Blue Ash AI");
			expect(branded, file).toContain("Blue Ash AI");
			expect(branded, file).not.toMatch(UPSTREAM_NAME);
		}
	});

	it("fixes the article so the new name reads correctly", () => {
		const consent = productNamed(readPage("consent.html"), "Blue Ash AI");

		// "An Orchestrator-managed session" -> "A Blue Ash AI-managed session".
		expect(consent).toContain("A Blue Ash AI-managed session");
		expect(consent).not.toContain("An Blue Ash AI");
	});

	it("leaves an upstream build exactly as written, article included", () => {
		for (const file of PAGES) {
			const source = readPage(file);
			expect(productNamed(source, "Orchestrator"), file).toBe(source);
		}
		expect(readPage("consent.html")).toContain("An Orchestrator-managed session");
	});

	it("keeps upstream's own Cloud service and longer identifiers alone", () => {
		expect(productNamed("Sign in to Orchestrator Cloud", "Blue Ash AI")).toBe("Sign in to Orchestrator Cloud");
		expect(productNamed("OrchestratorAgent", "Blue Ash AI")).toBe("OrchestratorAgent");
		expect(productNamed("the orchestrator session", "Blue Ash AI")).toBe("the orchestrator session");
	});
});
