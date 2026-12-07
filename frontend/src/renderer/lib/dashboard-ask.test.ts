import { describe, expect, it } from "vitest";
import {
	DASHBOARD_ASK_HEADER,
	DASHBOARD_ASK_INSTRUCTION,
	DASHBOARD_CHAT_PREAMBLE,
	dashboardChatSystemPrompt,
	dashboardSnapshotLines,
	type DashboardAskSnapshot,
} from "./dashboard-ask";

const snapshot: DashboardAskSnapshot = {
	workers: {
		active: 3,
		projects: 2,
		needsAttention: 1,
		stages: [
			{ column: "building", count: 1 },
			{ column: "validating", count: 0 },
			{ column: "needs_review", count: 1 },
			{ column: "ready", count: 1 },
		],
	},
	pullRequests: { open: 4, changes: 1, awaiting: 1, failing: 1, ready: 1 },
	automations: { enabled: 2, paused: 1, failed: 0 },
};

describe("dashboardSnapshotLines", () => {
	it("carries the dashboard's counts, and nothing else", () => {
		expect(dashboardSnapshotLines(snapshot)).toEqual([
			"- Active workers: 3 across 2 projects (working 1, validating 0, in review 1, ready to merge 1)",
			"- Workers that need me: 1",
			"- Open pull requests: 4 (changes requested 1, awaiting review 1, checks or conflicts 1, ready to merge 1)",
			"- Automations: 2 enabled, 1 paused, 0 with a failed last run",
		]);
	});

	it("says nothing about automations it could not read", () => {
		expect(dashboardSnapshotLines({ ...snapshot, automations: undefined }).join("\n")).not.toContain("Automations");
	});

	it("says a list could not be read instead of reporting zero for it", () => {
		const lines = dashboardSnapshotLines({ automations: snapshot.automations }).join("\n");
		expect(lines).toContain("- Workers: could not be read just now, so I don't know how many are running");
		expect(lines).toContain("- Pull requests: could not be read just now");
		// Nothing in it may read as a count of none.
		expect(lines).not.toContain("Active workers: 0");
		expect(lines).not.toContain("Open pull requests: 0");
	});
});

describe("dashboardChatSystemPrompt", () => {
	it("is the preamble, the counts block and the instruction", () => {
		expect(dashboardChatSystemPrompt(snapshot)).toBe(
			[
				DASHBOARD_CHAT_PREAMBLE,
				"",
				DASHBOARD_ASK_HEADER,
				...dashboardSnapshotLines(snapshot),
				"",
				DASHBOARD_ASK_INSTRUCTION,
			].join("\n"),
		);
	});

	it("rebuilds from the counts it is given, so a follow-up sees the day as it is now", () => {
		const later: DashboardAskSnapshot = { ...snapshot, workers: { ...snapshot.workers!, needsAttention: 4 } };
		expect(dashboardChatSystemPrompt(snapshot)).toContain("- Workers that need me: 1");
		expect(dashboardChatSystemPrompt(later)).toContain("- Workers that need me: 4");
	});
});
