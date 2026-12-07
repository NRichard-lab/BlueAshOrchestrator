import type { components } from "../../api/schema";
import { getApiBaseUrl } from "./api-client";

/**
 * The dashboard chat talks to exactly one model: the endpoint and model linked
 * to Local in Settings → Harness → Local. There is no agent argument here and
 * no hosted fallback anywhere in this module — when that link is missing the
 * surface says so instead of asking somebody else.
 */

export type LocalChatRole = "system" | "user" | "assistant";

export interface LocalChatTurn {
	role: LocalChatRole;
	content: string;
}

type LocalHarnessLink = components["schemas"]["ControllersLocalHarnessLink"];
type LocalChatReply = components["schemas"]["ControllersLocalChatResponse"];

/** Why the linked Local model cannot answer, as the daemon reports it. */
export type LocalChatFailureReason = "not_linked" | "unreachable" | "failed";

export interface LocalChatFailure {
	reason: LocalChatFailureReason;
	/** The daemon's or endpoint's own words, shown beside the failure. */
	detail: string;
}

/** Which endpoint and model the dashboard chat would use, if any. */
export interface LocalChatAvailability {
	linked: boolean;
	endpointName?: string;
	model?: string;
}

function detailFrom(body: unknown, fallback: string): string {
	if (body && typeof body === "object" && "error" in body && typeof (body as { error: unknown }).error === "string") {
		const error = (body as { error: string }).error.trim();
		if (error) return error;
	}
	return fallback;
}

function reasonFrom(body: unknown): LocalChatFailureReason {
	if (body && typeof body === "object" && "reason" in body) {
		const reason = (body as { reason: unknown }).reason;
		if (reason === "not_linked" || reason === "unreachable" || reason === "failed") return reason;
	}
	return "failed";
}

/**
 * Reads the Local link. A link that cannot be read at all is reported as not
 * linked with the reason, so the surface never implies a model is ready when it
 * does not know.
 */
export async function fetchLocalChatAvailability(): Promise<LocalChatAvailability> {
	const response = await fetch(`${getApiBaseUrl()}/api/v1/local-providers/harness-link`);
	if (!response.ok) throw new Error(await response.text());
	const link = (await response.json()) as LocalHarnessLink;
	return { linked: Boolean(link.linked), endpointName: link.endpointName, model: link.model };
}

/**
 * Asks the linked Local model for one reply. Rejects with a
 * {@link LocalChatFailure} so the caller can tell a missing link from an
 * endpoint that is not running.
 */
export async function sendLocalChat(messages: readonly LocalChatTurn[]): Promise<LocalChatReply> {
	let response: Response;
	try {
		response = await fetch(`${getApiBaseUrl()}/api/v1/local-providers/chat`, {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ messages }),
		});
	} catch (error) {
		// The daemon itself is unreachable, which is not the endpoint's fault.
		throw { reason: "failed", detail: error instanceof Error ? error.message : String(error) } satisfies LocalChatFailure;
	}
	const text = await response.text();
	let body: unknown;
	try {
		body = text ? JSON.parse(text) : null;
	} catch {
		body = null;
	}
	if (!response.ok) {
		throw {
			reason: reasonFrom(body),
			detail: detailFrom(body, text || `${response.status}`),
		} satisfies LocalChatFailure;
	}
	return body as LocalChatReply;
}

/** Narrows a thrown value to the failure shape {@link sendLocalChat} rejects with. */
export function isLocalChatFailure(error: unknown): error is LocalChatFailure {
	return Boolean(error) && typeof error === "object" && "reason" in (error as object) && "detail" in (error as object);
}
