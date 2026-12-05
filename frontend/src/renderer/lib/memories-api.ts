import { getApiBaseUrl } from "./api-client";

// The Memories API is hand-typed, like the other routes that are not in the generated schema.

export type MemoriesStoreState = "unconfigured" | "ready" | "missing" | "mismatched" | "damaged" | "locked";

export type MemoriesEngineState = "not_installed" | "installing" | "stopped" | "starting" | "running" | "error";

export type MemoriesStatus = {
	state: MemoriesStoreState;
	/** The exact folder the store is in; empty when none has been chosen. */
	homePath: string;
	storeId: string;
	reason?: string;
	defaultHome: string;
	pointerLocation: string;
	readOnly: boolean;
	warnings: string[];
	stats?: { memories: number; inTrash: number; attachments: number; versions: number; bytes: number };
	engine: {
		state: MemoriesEngineState;
		version: string;
		error?: string;
		runtimeDir: string;
		initialized: boolean;
		index: Record<string, number>;
		lastSync?: string;
		log: string;
	};
	legacyArtifactSessions: number;
};

export type MemoryAttachment = {
	id: string;
	memoryId: string;
	relPath: string;
	kind: "html" | "markdown" | "generic";
	contentType: string;
	size: number;
	sha256: string;
	modTime: string;
	versionCount: number;
	registered: boolean;
};

export type Memory = {
	id: string;
	scopeKind: "project" | "scratchpad" | "user";
	scopeId: string;
	title: string;
	note: string;
	originKind: string;
	originSessionId?: string;
	pinned: boolean;
	createdAt: string;
	updatedAt: string;
	deletedAt?: string;
	attachments: MemoryAttachment[];
};

export type MemoryHit = { memoryId: string; attachmentId: string; title: string; relPath: string; snippet: string };

export type MemorySearchResult = { keyword: MemoryHit[]; semantic: MemoryHit[]; semanticAvailable: boolean; semanticError?: string };

export type MemoriesImportReport = {
	status: "complete" | "incomplete" | "failed" | "running";
	sessions: number;
	filesImported: number;
	filesAlreadyImported: number;
	versionsImported: number;
	shareLinksImported: number;
	bytesCopied: number;
	reportPath: string;
	failures: Array<{ sessionId: string; path: string; error: string }>;
};

/** An API failure with the daemon's code, so callers can tell "unavailable" from a bad request. */
export class MemoriesApiError extends Error {
	constructor(message: string, readonly code: string, readonly status: number) {
		super(message);
	}
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
	const response = await fetch(`${getApiBaseUrl()}/api/v1/memories${path}`, {
		method,
		...(body === undefined ? {} : { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }),
	});
	if (response.status === 204) return undefined as T;
	const text = await response.text();
	let parsed: unknown;
	try {
		parsed = text ? JSON.parse(text) : undefined;
	} catch {
		parsed = undefined;
	}
	if (!response.ok) {
		const envelope = (parsed ?? {}) as { message?: string; code?: string };
		throw new MemoriesApiError(envelope.message || text || response.statusText, envelope.code ?? "", response.status);
	}
	return parsed as T;
}

export const memoriesApi = {
	status: () => request<MemoriesStatus>("GET", "/store"),
	createStore: (path: string) => request<MemoriesStatus>("POST", "/store/create", { path }),
	locateStore: (path: string) => request<MemoriesStatus>("POST", "/store/locate", { path }),
	moveStore: (path: string) => request<MemoriesStatus>("POST", "/store/move", { path }),
	list: (query: { sessionId?: string; trash?: boolean } = {}) => {
		const params = new URLSearchParams();
		if (query.sessionId) params.set("sessionId", query.sessionId);
		if (query.trash) params.set("trash", "true");
		return request<{ memories: Memory[] }>("GET", `?${params.toString()}`).then((r) => r.memories);
	},
	search: (query: string) => request<MemorySearchResult>("POST", "/search", { query }),
	remove: (id: string) => request<void>("DELETE", `/${encodeURIComponent(id)}`),
	restore: (id: string) => request<Memory>("POST", `/${encodeURIComponent(id)}/restore`),
	emptyTrash: () => request<{ removed: number }>("POST", "/trash/empty", { confirm: true }),
	exportAll: (destination: string) => request<{ destination: string; memories: number; files: number }>("POST", "/export", { destination }),
	importArtifacts: () => request<MemoriesImportReport>("POST", "/import"),
	engine: (action: "setup" | "start" | "stop" | "rebuild") => request<MemoriesStatus["engine"]>("POST", `/engine/${action}`),
	/** URL of a file's current content, for opening or previewing it. */
	contentUrl: (attachmentId: string) => `${getApiBaseUrl()}/api/v1/memories/attachments/${encodeURIComponent(attachmentId)}/content`,
};

export function formatBytes(bytes: number): string {
	if (bytes < 1024) return `${bytes} B`;
	const units = ["KB", "MB", "GB", "TB"];
	let value = bytes / 1024;
	let unit = 0;
	while (value >= 1024 && unit < units.length - 1) {
		value /= 1024;
		unit++;
	}
	return `${value >= 10 ? value.toFixed(0) : value.toFixed(1)} ${units[unit]}`;
}
