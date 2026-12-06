// @vitest-environment node
import { describe, expect, it } from "vitest";
import { dashboardOverview, dashboardReviews } from "./dashboard-overview";
import { boardKanbanColumnOrder } from "./session-presentation";
import type { PullRequestFacts, WorkspaceSession, WorkspaceSummary } from "../types/workspace";

function session(overrides: Partial<WorkspaceSession> & { id: string }): WorkspaceSession {
	return {
		status: "working",
		updatedAt: "2026-11-20T10:00:00Z",
		prs: [],
		...overrides,
	} as WorkspaceSession;
}

function project(id: string, name: string, sessions: WorkspaceSession[]): WorkspaceSummary {
	return { id, name, sessions } as WorkspaceSummary;
}

const name = (workspace: WorkspaceSummary) => workspace.name;

describe("dashboardOverview", () => {
	it("groups active workers from every project into the board's lanes", () => {
		const overview = dashboardOverview(
			[
				project("web", "Web app", [
					session({ id: "a", kanbanColumn: "building", title: "Add search" }),
					session({ id: "b", kanbanColumn: "needs_review", title: "Fix login", status: "changes_requested" }),
				]),
				project("api", "API", [session({ id: "c", kanbanColumn: "building", title: "Cache layer" })]),
			],
			boardKanbanColumnOrder,
			name,
			"Untitled task",
		);

		expect(overview.activeCount).toBe(3);
		expect(overview.projectCount).toBe(2);
		expect(overview.stages.map((stage) => stage.column)).toEqual(boardKanbanColumnOrder);
		const building = overview.stages.find((stage) => stage.column === "building");
		expect(building?.workers.map((worker) => worker.sessionId).sort()).toEqual(["a", "c"]);
		// The project travels with the worker, or a cross-project list says nothing.
		expect(building?.workers.find((worker) => worker.sessionId === "c")?.projectName).toBe("API");
	});

	it("counts finished work instead of listing it as running", () => {
		const overview = dashboardOverview(
			[
				project("web", "Web app", [
					session({ id: "merged", status: "merged", kanbanColumn: "archive" }),
					session({ id: "live", kanbanColumn: "validating" }),
				]),
			],
			boardKanbanColumnOrder,
			name,
			"Untitled task",
		);

		expect(overview.completedCount).toBe(1);
		expect(overview.activeCount).toBe(1);
		expect(overview.workers.map((worker) => worker.sessionId)).toEqual(["live"]);
	});

	it("leaves out orchestrators and terminated sessions", () => {
		const overview = dashboardOverview(
			[
				project("web", "Web app", [
					session({ id: "web-orchestrator", kind: "orchestrator", kanbanColumn: "building" }),
					session({ id: "gone", kanbanColumn: "building", isTerminated: true }),
					session({ id: "worker", kanbanColumn: "building" }),
				]),
			],
			boardKanbanColumnOrder,
			name,
			"Untitled task",
		);

		expect(overview.workers.map((worker) => worker.sessionId)).toEqual(["worker"]);
	});

	it("carries the daemon's phase and falls back to no phase without one", () => {
		const overview = dashboardOverview(
			[
				project("web", "Web app", [
					session({ id: "phased", kanbanColumn: "validating", displayStatus: "Fixing CI failures" }),
					session({ id: "bare", kanbanColumn: "validating", displayStatus: "   " }),
				]),
			],
			boardKanbanColumnOrder,
			name,
			"Untitled task",
		);

		const workers = new Map(overview.workers.map((worker) => [worker.sessionId, worker]));
		expect(workers.get("phased")?.phase).toBe("Fixing CI failures");
		// Blank is not a phase; the row falls back to the status label instead.
		expect(workers.get("bare")?.phase).toBeUndefined();
	});

	it("names an untitled task and counts the ones needing a person", () => {
		const overview = dashboardOverview(
			[
				project("web", "Web app", [
					session({ id: "nameless", kanbanColumn: "building" }),
					session({ id: "blocked", kanbanColumn: "needs_review", status: "needs_input" }),
				]),
			],
			boardKanbanColumnOrder,
			name,
			"Untitled task",
		);

		expect(overview.workers.find((worker) => worker.sessionId === "nameless")?.title).toBe("Untitled task");
		expect(overview.attentionCount).toBe(1);
	});

	it("orders every lane by most recent activity", () => {
		const overview = dashboardOverview(
			[
				project("web", "Web app", [
					session({ id: "older", kanbanColumn: "building", updatedAt: "2026-11-19T08:00:00Z" }),
					session({ id: "newer", kanbanColumn: "building", updatedAt: "2026-11-21T08:00:00Z" }),
				]),
			],
			boardKanbanColumnOrder,
			name,
			"Untitled task",
		);

		expect(overview.workers.map((worker) => worker.sessionId)).toEqual(["newer", "older"]);
	});
});

function pr(number: number, overrides: Partial<PullRequestFacts> = {}): PullRequestFacts {
	return {
		url: `https://github.com/acme/app/pull/${number}`,
		number,
		state: "open",
		ci: "passing",
		review: "approved",
		mergeability: "mergeable",
		reviewComments: false,
		updatedAt: "2026-11-20T10:00:00Z",
		...overrides,
	};
}

describe("dashboardReviews", () => {
	it("lists every live worker's open pull requests with what is stopping each", () => {
		const reviews = dashboardReviews(
			[
				project("web", "Web app", [
					session({ id: "a", title: "Add search", prs: [pr(11, { review: "changes_requested" })] }),
					session({ id: "b", title: "Fix login", prs: [pr(12)] }),
				]),
				project("api", "API", [
					session({ id: "c", title: "Cache layer", prs: [pr(13, { ci: "failing" }), pr(14, { review: "review_required" })] }),
				]),
			],
			name,
			"Untitled task",
		);

		expect(reviews.openCount).toBe(4);
		expect(reviews.changesCount).toBe(1);
		expect(reviews.failingCount).toBe(1);
		expect(reviews.awaitingCount).toBe(1);
		expect(reviews.readyCount).toBe(1);
		// What a person has to act on leads; a PR only waiting on a reviewer comes last.
		expect(reviews.pullRequests.map((item) => item.number)).toEqual([11, 13, 12, 14]);
		const failing = reviews.pullRequests.find((item) => item.number === 13);
		expect(failing).toMatchObject({ blocker: "checks", sessionId: "c", projectName: "API", repository: "app", title: "Cache layer" });
		expect(reviews.pullRequests.find((item) => item.number === 12)?.blocker).toBeUndefined();
	});

	it("leaves out merged and closed pull requests, orchestrators, and terminated workers", () => {
		const reviews = dashboardReviews(
			[
				project("web", "Web app", [
					session({ id: "done", prs: [pr(1, { state: "merged" }), pr(2, { state: "closed" })] }),
					session({ id: "gone", isTerminated: true, prs: [pr(3)] }),
					session({ id: "lead", kind: "orchestrator", prs: [pr(4)] }),
					session({ id: "draft", prs: [pr(5, { state: "draft" })] }),
				]),
			],
			name,
			"Untitled task",
		);

		expect(reviews.pullRequests.map((item) => item.number)).toEqual([5]);
		expect(reviews.pullRequests[0]?.blocker).toBe("draft");
		expect(reviews.readyCount).toBe(0);
	});

	it("counts unanswered review threads with requested changes and conflicts with failing checks", () => {
		const reviews = dashboardReviews(
			[
				project("web", "Web app", [
					session({ id: "a", prs: [pr(1, { reviewComments: true }), pr(2, { mergeability: "conflicting" })] }),
					session({
						id: "b",
						prs: [pr(3, { ci: "unknown", failingChecks: [{ name: "build", status: "cancelled", conclusion: "cancelled" }] })],
					}),
				]),
			],
			name,
			"Untitled task",
		);

		expect(reviews.changesCount).toBe(1);
		expect(reviews.failingCount).toBe(2);
		expect(reviews.pullRequests.find((item) => item.number === 3)?.blocker).toBe("cancelled");
	});
});
