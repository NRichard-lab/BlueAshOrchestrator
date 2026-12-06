import { prBlockReason, prRepositoryFromUrl, prRepositoryShortName, type PRBlockReason } from "./pr-display";
import {
	openPRs,
	sessionIsActive,
	sessionNeedsAttention,
	toKanbanColumn,
	workerSessions,
	type KanbanColumn,
	type SessionStatus,
	type WorkspaceSession,
	type WorkspaceSummary,
} from "../types/workspace";

/** One active worker, with the project it belongs to carried alongside it. */
export interface DashboardWorker {
	sessionId: string;
	projectId: string;
	projectName: string;
	hostId?: string;
	title: string;
	/** The lane the daemon put it in: building, validating, needs_review, ready. */
	stage: KanbanColumn;
	/**
	 * What is happening inside the stage, in the daemon's words ("Reviewing",
	 * "Fixing CI failures"). Absent from a daemon too old to derive one, which is
	 * why the stage label has to stand on its own.
	 */
	phase?: string;
	status: SessionStatus;
	needsAttention: boolean;
	updatedAt: string;
}

export interface DashboardStage {
	column: KanbanColumn;
	workers: DashboardWorker[];
}

export interface DashboardOverview {
	/** Active workers grouped by stage, in the order given to the function. */
	stages: DashboardStage[];
	/** Every active worker, newest first, across all projects. */
	workers: DashboardWorker[];
	activeCount: number;
	attentionCount: number;
	/** Workers whose delivery is finished: the lane the board calls done. */
	completedCount: number;
	/** Projects contributing at least one active worker. */
	projectCount: number;
}

const DONE: KanbanColumn = "archive";

function workerTitle(session: WorkspaceSession, fallback: string): string {
	const title = session.title?.trim();
	return title && title.length > 0 ? title : fallback;
}

/**
 * Fold every project's worker sessions into one cross-project view: who is
 * working, which stage they are in, and what phase that stage is at.
 *
 * Kept apart from the component so the grouping can be tested without a router
 * or a query client. The stage order is the caller's (the board's lane order),
 * so the dashboard and the board never disagree about which lane comes first.
 *
 * `projectName` resolves a project's display name — the standalone workspace
 * has a translated one rather than a stored one.
 */
export function dashboardOverview(
	workspaces: readonly WorkspaceSummary[],
	stageOrder: readonly KanbanColumn[],
	projectName: (workspace: WorkspaceSummary) => string,
	untitled: string,
): DashboardOverview {
	const active: DashboardWorker[] = [];
	let completedCount = 0;

	for (const workspace of workspaces) {
		for (const session of workerSessions(workspace.sessions ?? [])) {
			const stage = toKanbanColumn(session.kanbanColumn, session.status);
			// A finished worker is counted and then left out of the lanes: the
			// lanes answer "who is working now", which a merged task is not.
			if (stage === DONE) {
				completedCount++;
				continue;
			}
			if (!sessionIsActive(session)) continue;
			active.push({
				sessionId: session.id,
				projectId: workspace.id,
				projectName: projectName(workspace),
				hostId: workspace.hostId,
				title: workerTitle(session, untitled),
				stage,
				phase: session.displayStatus?.trim() || undefined,
				status: session.status,
				needsAttention: sessionNeedsAttention(session),
				updatedAt: session.updatedAt,
			});
		}
	}

	// Newest activity first, so the busiest work is at the top of every lane.
	active.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));

	return {
		stages: stageOrder.map((column) => ({ column, workers: active.filter((worker) => worker.stage === column) })),
		workers: active,
		activeCount: active.length,
		attentionCount: active.filter((worker) => worker.needsAttention).length,
		completedCount,
		projectCount: new Set(active.map((worker) => worker.projectId)).size,
	};
}

/** One pull request still in flight, with the worker that owns it. */
export interface DashboardPullRequest {
	/** Stable across refreshes: the PR's own address. */
	key: string;
	number: number;
	/** The repository's short name, when the address names one. */
	repository?: string;
	sessionId: string;
	projectId: string;
	projectName: string;
	hostId?: string;
	title: string;
	/** The first thing stopping a merge; undefined when nothing known is. */
	blocker?: PRBlockReason;
	updatedAt: string;
}

export interface DashboardReviews {
	/** Open and draft pull requests, the ones that need a person first. */
	pullRequests: DashboardPullRequest[];
	openCount: number;
	/** A reviewer asked for changes, or left threads to answer. */
	changesCount: number;
	/** Waiting on a review nobody has given yet. */
	awaitingCount: number;
	/** Failing checks or a merge conflict. */
	failingCount: number;
	/** Nothing known is stopping the merge. */
	readyCount: number;
}

// What a person has to act on sorts first; a PR that is only waiting on CI last.
const blockerRank: Record<PRBlockReason | "ready", number> = {
	changes: 0,
	threads: 1,
	conflict: 2,
	checks: 3,
	cancelled: 4,
	ready: 5,
	review: 6,
	draft: 7,
	checking: 8,
};

/**
 * Every live worker's open pull requests, across all projects, with the review
 * state the daemon already derived for each. Reads the same facts the board
 * cards do, so the two never disagree about a PR.
 */
export function dashboardReviews(
	workspaces: readonly WorkspaceSummary[],
	projectName: (workspace: WorkspaceSummary) => string,
	untitled: string,
): DashboardReviews {
	const pullRequests: DashboardPullRequest[] = [];
	for (const workspace of workspaces) {
		for (const session of workerSessions(workspace.sessions ?? [])) {
			if (!sessionIsActive(session)) continue;
			for (const pr of openPRs(session)) {
				const repository = prRepositoryFromUrl(pr.url);
				pullRequests.push({
					key: pr.url || `${workspace.id}:${session.id}:${pr.number}`,
					number: pr.number,
					repository: repository ? prRepositoryShortName(repository) : undefined,
					sessionId: session.id,
					projectId: workspace.id,
					projectName: projectName(workspace),
					hostId: workspace.hostId,
					title: workerTitle(session, untitled),
					blocker: prBlockReason({
						state: pr.state,
						ci: pr.ci,
						mergeability: pr.mergeability,
						review: pr.review,
						threads: pr.reviewComments,
						cancelled: pr.ci === "unknown" && (pr.failingChecks ?? []).some((check) => check.status === "cancelled"),
					}),
					updatedAt: pr.updatedAt,
				});
			}
		}
	}

	pullRequests.sort(
		(a, b) => blockerRank[a.blocker ?? "ready"] - blockerRank[b.blocker ?? "ready"] || b.updatedAt.localeCompare(a.updatedAt),
	);

	const count = (...reasons: Array<PRBlockReason | undefined>) =>
		pullRequests.filter((pr) => reasons.includes(pr.blocker)).length;

	return {
		pullRequests,
		openCount: pullRequests.length,
		changesCount: count("changes", "threads"),
		awaitingCount: count("review"),
		failingCount: count("checks", "conflict", "cancelled"),
		readyCount: count(undefined),
	};
}
