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

// Sent as an agent instruction, so it stays in English in every locale, as the
// Report a problem prompt does. A person reads it too: it sits above their
// question in the new chat's composer.
export const DASHBOARD_ASK_HEADER = "Snapshot of Blue Assistant today (counts only):";

/**
 * Headers earlier versions wrote, newest first. A draft still holding one is
 * recognized, so renaming the header never costs someone the text they typed
 * under it.
 */
const PREVIOUS_ASK_HEADERS = ["Snapshot of my dashboard today (counts only):"] as const;

/** Every header a draft may have been written with, this version's first. */
const ASK_HEADERS = [DASHBOARD_ASK_HEADER, ...PREVIOUS_ASK_HEADERS];

/** Closes the snapshot block, and marks where a previous ask's question begins. */
export const DASHBOARD_ASK_INSTRUCTION = "Answer from this snapshot. Ask me before looking anywhere else.";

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
	return [DASHBOARD_ASK_HEADER, ...lines, "", DASHBOARD_ASK_INSTRUCTION, "", oneLine(question)].join("\n");
}

/**
 * What a previous ask left in the draft: the header, the counts, the
 * instruction, and the one-line question under it. Everything after that block
 * is the person's own text and is kept.
 *
 * A draft whose block can no longer be recognized (its instruction line edited
 * away) is left whole and treated as typed text: a second snapshot above it is
 * visible and editable, while text thrown away is not recoverable.
 */
function withoutPreviousAsk(draft: string): string {
	if (!ASK_HEADERS.some((header) => draft.startsWith(header))) return draft.trim();
	const lines = draft.split("\n");
	const instruction = lines.indexOf(DASHBOARD_ASK_INSTRUCTION);
	// The instruction, a blank line, then the question: the rest is theirs.
	if (instruction === -1 || instruction + 2 >= lines.length) return draft.trim();
	return lines.slice(instruction + 3).join("\n").trim();
}

/**
 * Puts the question, with the snapshot above it, in the new chat's composer.
 * Nothing is sent: the person reads it, picks the agent and its permissions as
 * for any other task, and presses send themselves.
 *
 * Text already typed there is kept below the question, however many times the
 * question is asked: only the previous ask's own block is replaced, so asking
 * twice neither stacks two snapshots nor loses what the person wrote.
 * Returns false when the draft could not be saved.
 */
export function draftDashboardQuestion(snapshot: DashboardAskSnapshot, question: string, storage?: DraftStorage): boolean {
	const scope = newChatDraftScope();
	const typed = withoutPreviousAsk(readChatSessionDraft(scope, storage).composer.text);
	const prompt = dashboardAskPrompt(snapshot, question);
	if (!writeChatComposerText(scope, typed ? `${prompt}\n\n${typed}` : prompt, storage).ok) return false;
	// The new chat page re-reads a draft written from outside it.
	useUiStore.setState((state) => ({ newChatDraftRevision: state.newChatDraftRevision + 1 }));
	return true;
}
