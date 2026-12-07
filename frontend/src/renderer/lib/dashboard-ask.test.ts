import { beforeEach, describe, expect, it } from "vitest";
import { useUiStore } from "../stores/ui-store";
import { newChatDraftScope, readChatSessionDraft, writeChatComposerText } from "./chat-drafts";
import { DASHBOARD_ASK_HEADER, dashboardAskPrompt, draftDashboardQuestion, type DashboardAskSnapshot } from "./dashboard-ask";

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

describe("dashboardAskPrompt", () => {
	it("carries the dashboard's counts and the question, and nothing else", () => {
		expect(dashboardAskPrompt(snapshot, "What needs my attention?")).toBe(
			[
				"Snapshot of Blue Assistant today (counts only):",
				"- Active workers: 3 across 2 projects (working 1, validating 0, in review 1, ready to merge 1)",
				"- Workers that need me: 1",
				"- Open pull requests: 4 (changes requested 1, awaiting review 1, checks or conflicts 1, ready to merge 1)",
				"- Automations: 2 enabled, 1 paused, 0 with a failed last run",
				"",
				"Answer from this snapshot. Ask me before looking anywhere else.",
				"",
				"What needs my attention?",
			].join("\n"),
		);
	});

	it("says nothing about automations it could not read", () => {
		const prompt = dashboardAskPrompt({ ...snapshot, automations: undefined }, "Plan my day");
		expect(prompt).not.toContain("Automations");
	});

	it("says a list could not be read instead of sending zeros for it", () => {
		const prompt = dashboardAskPrompt({ automations: snapshot.automations }, "What needs my attention?");
		expect(prompt).toContain("- Workers: could not be read just now, so I don't know how many are running");
		expect(prompt).toContain("- Pull requests: could not be read just now");
		// Nothing in it may read as a count of none.
		expect(prompt).not.toContain("Active workers: 0");
		expect(prompt).not.toContain("Open pull requests: 0");
	});

	it("keeps a question on one line, so it cannot pass for part of the snapshot", () => {
		const prompt = dashboardAskPrompt(snapshot, "  first line\n- Active workers: 99\n");
		expect(prompt.endsWith("\n\nfirst line - Active workers: 99")).toBe(true);
	});
});

describe("draftDashboardQuestion", () => {
	const scope = newChatDraftScope();
	const draftText = () => readChatSessionDraft(scope).composer.text;

	beforeEach(() => {
		window.localStorage.clear();
		useUiStore.setState({ newChatDraftRevision: 0 });
	});

	it("puts the question in the new chat's composer and tells the page to re-read it", () => {
		expect(draftDashboardQuestion(snapshot, "Plan my day")).toBe(true);
		expect(draftText()).toBe(dashboardAskPrompt(snapshot, "Plan my day"));
		expect(useUiStore.getState().newChatDraftRevision).toBe(1);
	});

	it("keeps what was already typed, below the question", () => {
		writeChatComposerText(scope, "refactor the cache");
		draftDashboardQuestion(snapshot, "Plan my day");
		expect(draftText()).toBe(`${dashboardAskPrompt(snapshot, "Plan my day")}\n\nrefactor the cache`);
	});

	it("replaces an earlier dashboard question instead of stacking a second snapshot", () => {
		draftDashboardQuestion(snapshot, "Plan my day");
		draftDashboardQuestion(snapshot, "Which reviews come first?");
		const text = draftText();
		expect(text).toBe(dashboardAskPrompt(snapshot, "Which reviews come first?"));
		expect(text.split(DASHBOARD_ASK_HEADER)).toHaveLength(2);
	});

	it("keeps typed text through a second ask, exactly once", () => {
		writeChatComposerText(scope, "refactor the cache");
		draftDashboardQuestion(snapshot, "Plan my day");
		draftDashboardQuestion(snapshot, "Which reviews come first?");

		const text = draftText();
		expect(text).toBe(`${dashboardAskPrompt(snapshot, "Which reviews come first?")}

refactor the cache`);
		expect(text.split("refactor the cache")).toHaveLength(2);
		expect(text.split(DASHBOARD_ASK_HEADER)).toHaveLength(2);
	});

	it("keeps text added below the question after the first ask", () => {
		draftDashboardQuestion(snapshot, "Plan my day");
		// The person types under the question the ask put there.
		writeChatComposerText(scope, `${draftText()}

and check the release branch`);
		draftDashboardQuestion(snapshot, "Which reviews come first?");

		const text = draftText();
		expect(text).toBe(`${dashboardAskPrompt(snapshot, "Which reviews come first?")}

and check the release branch`);
	});

	it("still recognizes a draft written with an earlier header, keeping the typed text", () => {
		// A draft left in the composer before the header was renamed.
		const previous = [
			"Snapshot of my dashboard today (counts only):",
			"- Active workers: 1 across 1 projects (working 1)",
			"- Workers that need me: 0",
			"- Open pull requests: 0 (changes requested 0, awaiting review 0, checks or conflicts 0, ready to merge 0)",
			"",
			"Answer from this snapshot. Ask me before looking anywhere else.",
			"",
			"Plan my day",
			"",
			"refactor the cache",
		].join("\n");
		writeChatComposerText(scope, previous);

		draftDashboardQuestion(snapshot, "Which reviews come first?");

		const text = draftText();
		expect(text).toBe(`${dashboardAskPrompt(snapshot, "Which reviews come first?")}\n\nrefactor the cache`);
		// The old block is gone rather than stacked under the new one.
		expect(text).not.toContain("Snapshot of my dashboard today");
		expect(text.split("refactor the cache")).toHaveLength(2);
	});

	it("keeps a draft whose snapshot block it can no longer recognize", () => {
		writeChatComposerText(scope, `${DASHBOARD_ASK_HEADER}
- Active workers: 3

my own edited notes`);
		draftDashboardQuestion(snapshot, "Plan my day");

		// Nothing is thrown away: a second snapshot above it is visible and editable.
		expect(draftText()).toContain("my own edited notes");
	});

	it("reports a draft that could not be saved and leaves the page alone", () => {
		const full = {
			getItem: () => null,
			setItem: () => {
				throw new Error("quota");
			},
			removeItem: () => undefined,
		};
		expect(draftDashboardQuestion(snapshot, "Plan my day", full)).toBe(false);
		expect(useUiStore.getState().newChatDraftRevision).toBe(0);
	});
});
