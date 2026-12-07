import { prBlockReason, prRepositoryFromUrl, prRepositoryShortName, toMergeabilityState, type PRBlockReason } from "./pr-display";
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

/**
 * Where a pull request stands on this page: the first thing stopping a merge,
 * `ready` only when the provider would merge it and its checks were read.
 *
 * `checks_unknown` is the state the board cards can resolve and this page
 * cannot. The daemon reports unknown CI both for a repository that runs no
 * checks and for checks it has not read yet; the cards tell them apart with
 * `prHasNoChecks` over loaded PR details, which the workspace list does not
 * carry. Rather than call it "Checks running" (a wait that may never end) or
 * "Ready to merge" (a readiness nobody confirmed), the page says the checks
 * are unknown and leaves it out of the ready count.
 *
 * `provider_blocked` is the provider refusing the merge for a reason of its
 * own — branch protection, a required review this PR's facts do not name, a
 * merge queue. Passing checks and an approval do not override it: only
 * `mergeable` is ready, exactly as `prCanMerge` gates the merge button.
 */
export type DashboardPRState = PRBlockReason | "checks_unknown" | "provider_blocked" | "ready";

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
	state: DashboardPRState;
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
	/** Nothing known is stopping the merge, and its checks were read. */
	readyCount: number;
}

// What a person has to act on sorts first; a PR that is only waiting on CI last.
const stateRank: Record<DashboardPRState, number> = {
	changes: 0,
	threads: 1,
	conflict: 2,
	checks: 3,
	cancelled: 4,
	provider_blocked: 5,
	ready: 6,
	review: 7,
	checks_unknown: 8,
	draft: 9,
	checking: 10,
};

/**
 * What is left once no blocking reason was found: readiness has to be positive,
 * so a merge the provider still refuses, or checks nobody read, is not it.
 */
function prState(ci: string, mergeability: ReturnType<typeof toMergeabilityState>): DashboardPRState {
	if (mergeability !== "mergeable") return "provider_blocked";
	return ci === "unknown" ? "checks_unknown" : "ready";
}

/**
 * Every live worker's open pull requests, across all projects, with the review
 * state the daemon already derived for each.
 *
 * These are the workspace list's PR facts, the same ones the board cards start
 * from. The cards additionally load each PR's details; where that changes the
 * answer — telling a repository with no checks from checks not yet read — this
 * page reports {@link DashboardPRState.checks_unknown} rather than guessing
 * either way.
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
				const cancelled = pr.ci === "unknown" && (pr.failingChecks ?? []).some((check) => check.status === "cancelled");
				// An unrecognized value reads as unknown, never as permission to merge.
				const mergeability = toMergeabilityState(pr.mergeability);
				// noChecks keeps unknown CI from masking the reasons behind it: a PR
				// with changes requested reads that way whether or not its checks were
				// read. Unknown CI is then reported on its own, below.
				const blocker = prBlockReason({
					state: pr.state,
					ci: pr.ci,
					mergeability,
					review: pr.review,
					threads: pr.reviewComments,
					cancelled,
					noChecks: true,
				});
				pullRequests.push({
					key: pr.url || `${workspace.id}:${session.id}:${pr.number}`,
					number: pr.number,
					repository: repository ? prRepositoryShortName(repository) : undefined,
					sessionId: session.id,
					projectId: workspace.id,
					projectName: projectName(workspace),
					hostId: workspace.hostId,
					title: workerTitle(session, untitled),
					state: blocker ?? prState(pr.ci, mergeability),
					updatedAt: pr.updatedAt,
				});
			}
		}
	}

	pullRequests.sort((a, b) => stateRank[a.state] - stateRank[b.state] || b.updatedAt.localeCompare(a.updatedAt));

	const count = (...states: DashboardPRState[]) => pullRequests.filter((pr) => states.includes(pr.state)).length;

	return {
		pullRequests,
		openCount: pullRequests.length,
		changesCount: count("changes", "threads"),
		awaitingCount: count("review"),
		failingCount: count("checks", "conflict", "cancelled"),
		readyCount: count("ready"),
	};
}
