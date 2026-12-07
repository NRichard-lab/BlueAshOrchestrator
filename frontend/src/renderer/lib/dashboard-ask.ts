import type { KanbanColumn } from "../types/workspace";

/**
 * What a question about today tells the model: counts, and nothing else. No
 * task titles, project names, paths, pull request addresses, automation
 * prompts, or memory contents leave the page, so a question about the day
 * shares no more than the numbers already on screen.
 */
export interface DashboardAskSnapshot {
	/**
	 * Absent while the workspace list is loading or could not be read. A
	 * dashboard that cannot see the workers must not tell an agent there are
	 * none, so the snapshot says it could not be read instead.
	 */
	workers?: {
		active: number;
		projects: number;
		needsAttention: number;
		stages: ReadonlyArray<{ column: KanbanColumn; count: number }>;
	};
	/** Absent with {@link workers}: both are read from the same workspace list. */
	pullRequests?: { open: number; changes: number; awaiting: number; failing: number; ready: number };
	/** Absent while the automations list is loading or could not be read. */
	automations?: { enabled: number; paused: number; failed: number };
}

// Sent as a model instruction, so it stays in English in every locale, as the
// Report a problem prompt does.
export const DASHBOARD_CHAT_PREAMBLE =
	"You answer questions about today's work on this computer. Everything you know about it is the snapshot below.";

/** Opens the counts block. */
export const DASHBOARD_ASK_HEADER = "Snapshot of today (counts only):";

/** Closes the snapshot block. */
export const DASHBOARD_ASK_INSTRUCTION = "Answer from this snapshot. Ask me before looking anywhere else.";

const STAGE_NAMES: Partial<Record<KanbanColumn, string>> = {
	building: "working",
	validating: "validating",
	needs_review: "in review",
	ready: "ready to merge",
};

/**
 * The counts block, one line per list. A list that could not be read says so
 * rather than reporting zero, so the model never treats an unread list as an
 * empty one.
 */
export function dashboardSnapshotLines(snapshot: DashboardAskSnapshot): string[] {
	const lines: string[] = [];
	if (snapshot.workers) {
		const { active, projects, needsAttention, stages } = snapshot.workers;
		const byStage = stages
			.map((stage) => `${STAGE_NAMES[stage.column] ?? stage.column.replace(/_/g, " ")} ${stage.count}`)
			.join(", ");
		lines.push(`- Active workers: ${active} across ${projects} projects${byStage ? ` (${byStage})` : ""}`);
		lines.push(`- Workers that need me: ${needsAttention}`);
	} else {
		lines.push("- Workers: could not be read just now, so I don't know how many are running");
	}
	if (snapshot.pullRequests) {
		const prs = snapshot.pullRequests;
		lines.push(
			`- Open pull requests: ${prs.open} (changes requested ${prs.changes}, awaiting review ${prs.awaiting}, checks or conflicts ${prs.failing}, ready to merge ${prs.ready})`,
		);
	} else {
		lines.push("- Pull requests: could not be read just now");
	}
	if (snapshot.automations) {
		const { enabled, paused, failed } = snapshot.automations;
		lines.push(`- Automations: ${enabled} enabled, ${paused} paused, ${failed} with a failed last run`);
	}
	return lines;
}

/**
 * The system message every turn of the dashboard chat carries, so a follow-up
 * is answered against the same day as the question that opened it. It is
 * rebuilt as the counts change, which is why a long conversation keeps
 * answering from what is on screen now rather than from what was there when it
 * started.
 */
export function dashboardChatSystemPrompt(snapshot: DashboardAskSnapshot): string {
	return [
		DASHBOARD_CHAT_PREAMBLE,
		"",
		DASHBOARD_ASK_HEADER,
		...dashboardSnapshotLines(snapshot),
		"",
		DASHBOARD_ASK_INSTRUCTION,
	].join("\n");
}
