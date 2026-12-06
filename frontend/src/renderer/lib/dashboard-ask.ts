import { useUiStore } from "../stores/ui-store";
import type { KanbanColumn } from "../types/workspace";
import { newChatDraftScope, readChatSessionDraft, writeChatComposerText, type DraftStorage } from "./chat-drafts";

/**
 * What "Ask about today" tells an agent about the dashboard: counts, and
 * nothing else. No task titles, project names, paths, pull request addresses,
 * automation prompts, or memory contents leave the page, so a question about
 * the day shares no more than the numbers already on screen.
 */
export interface DashboardAskSnapshot {
	activeWorkers: number;
	projects: number;
	needsAttention: number;
	stages: ReadonlyArray<{ column: KanbanColumn; count: number }>;
	pullRequests: { open: number; changes: number; awaiting: number; failing: number; ready: number };
	/** Absent while the automations list is loading or could not be read. */
	automations?: { enabled: number; paused: number; failed: number };
}

// Sent as an agent instruction, so it stays in English in every locale, as the
// Report a problem prompt does.
export const DASHBOARD_ASK_HEADER = "Snapshot of my dashboard today (counts only):";

const STAGE_NAMES: Partial<Record<KanbanColumn, string>> = {
	building: "working",
	validating: "validating",
	needs_review: "in review",
	ready: "ready to merge",
};

/** One line of text only: a question never carries a second paragraph into the snapshot. */
function oneLine(question: string): string {
	return question.replace(/\s+/g, " ").trim();
}

export function dashboardAskPrompt(snapshot: DashboardAskSnapshot, question: string): string {
	const stages = snapshot.stages
		.map((stage) => `${STAGE_NAMES[stage.column] ?? stage.column.replace(/_/g, " ")} ${stage.count}`)
		.join(", ");
	const prs = snapshot.pullRequests;
	const lines = [
		`- Active workers: ${snapshot.activeWorkers} across ${snapshot.projects} projects${stages ? ` (${stages})` : ""}`,
		`- Workers that need me: ${snapshot.needsAttention}`,
		`- Open pull requests: ${prs.open} (changes requested ${prs.changes}, awaiting review ${prs.awaiting}, checks or conflicts ${prs.failing}, ready to merge ${prs.ready})`,
	];
	if (snapshot.automations) {
		const { enabled, paused, failed } = snapshot.automations;
		lines.push(`- Automations: ${enabled} enabled, ${paused} paused, ${failed} with a failed last run`);
	}
	return [
		DASHBOARD_ASK_HEADER,
		...lines,
		"",
		"Answer from this snapshot. Ask me before looking anywhere else.",
		"",
		oneLine(question),
	].join("\n");
}

/**
 * Puts the question, with the snapshot above it, in the new chat's composer.
 * Nothing is sent: the person reads it, picks the agent and its permissions as
 * for any other task, and presses send themselves.
 *
 * Text already typed there is kept below the question. An earlier dashboard
 * question is replaced, so asking twice does not stack two snapshots.
 * Returns false when the draft could not be saved.
 */
export function draftDashboardQuestion(snapshot: DashboardAskSnapshot, question: string, storage?: DraftStorage): boolean {
	const scope = newChatDraftScope();
	const draft = readChatSessionDraft(scope, storage).composer.text;
	const typed = draft.startsWith(DASHBOARD_ASK_HEADER) ? "" : draft.trim();
	const prompt = dashboardAskPrompt(snapshot, question);
	if (!writeChatComposerText(scope, typed ? `${prompt}\n\n${typed}` : prompt, storage).ok) return false;
	// The new chat page re-reads a draft written from outside it.
	useUiStore.setState((state) => ({ newChatDraftRevision: state.newChatDraftRevision + 1 }));
	return true;
}
