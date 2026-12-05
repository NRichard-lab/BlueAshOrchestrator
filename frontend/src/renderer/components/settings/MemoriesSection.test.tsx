import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { aoBridge } from "../../lib/bridge";
import type { MemoriesStatus } from "../../lib/memories-api";
import { MemoriesSection } from "./MemoriesSection";

const HOME = "C:\\Users\\me\\AppData\\Local\\BlueAshAI\\Memories";

function status(overrides: Partial<MemoriesStatus>): MemoriesStatus {
	return {
		state: "ready",
		homePath: HOME,
		storeId: "store-1",
		defaultHome: HOME,
		pointerLocation: "HKEY_CURRENT_USER\\Software\\BlueAshAI\\Memories",
		readOnly: false,
		warnings: [],
		stats: { memories: 2, inTrash: 0, attachments: 5, versions: 7, bytes: 2048 },
		engine: { state: "not_installed", version: "1.3.1", runtimeDir: "R", initialized: false, index: {}, log: "L" },
		legacyArtifactSessions: 0,
		...overrides,
	};
}

/** A daemon that answers the Memories routes and records what was asked of it. */
function daemon(initial: MemoriesStatus) {
	const state = { current: initial, calls: [] as Array<{ method: string; path: string; body: unknown }> };
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const path = String(input).replace(/^.*\/api\/v1\/memories/, "");
			const method = init?.method ?? "GET";
			const body = init?.body ? JSON.parse(String(init.body)) : undefined;
			state.calls.push({ method, path, body });
			const json = (value: unknown, code = 200) => new Response(JSON.stringify(value), { status: code, headers: { "Content-Type": "application/json" } });
			if (path === "/store") return json(state.current);
			if (path === "/store/create" || path === "/store/locate") {
				state.current = status({ homePath: (body as { path: string }).path });
				return json(state.current);
			}
			if (path === "/import") return json({ status: "incomplete", sessions: 3, filesImported: 9, filesAlreadyImported: 1, versionsImported: 4, shareLinksImported: 2, bytesCopied: 10, reportPath: "R.json", failures: [{ sessionId: "s1", path: "a.html", error: "hash mismatch" }] });
			if (path.startsWith("?")) return json({ memories: path.includes("trash") ? [] : [{ id: "m1", title: "Quarterly report", attachments: [{ id: "a1" }, { id: "a2" }] }] });
			return json({});
		}),
	);
	return state;
}

describe("MemoriesSection", () => {
	beforeEach(() => {
		vi.spyOn(aoBridge.app, "openMemoriesPath").mockResolvedValue(undefined);
		vi.spyOn(aoBridge.app, "chooseDirectory").mockResolvedValue(null);
	});
	afterEach(() => {
		cleanup();
		vi.unstubAllGlobals();
		vi.restoreAllMocks();
	});

	it("is off until a folder is chosen, and creates the suggested one only when asked", async () => {
		const api = daemon(status({ state: "unconfigured", homePath: "", storeId: "", stats: undefined, reason: "No Memories folder has been chosen yet." }));
		render(<MemoriesSection />);

		expect(await screen.findByTestId("memories-default-home")).toHaveTextContent(HOME);
		// Showing the panel asks for status only: nothing is created by looking.
		expect(api.calls.every((call) => call.method === "GET")).toBe(true);

		fireEvent.click(screen.getByRole("button", { name: "Use this folder" }));
		await waitFor(() => expect(api.calls).toContainEqual({ method: "POST", path: "/store/create", body: { path: HOME } }));
		expect(await screen.findByTestId("memories-home")).toHaveTextContent(HOME);
	});

	it("shows the exact folder and opens it", async () => {
		daemon(status({}));
		render(<MemoriesSection />);

		expect(await screen.findByTestId("memories-home")).toHaveTextContent(HOME);
		expect(screen.getByText("2 memories, 5 files, 7 versions, 2.0 KB")).toBeInTheDocument();
		expect(await screen.findByText(/Quarterly report/)).toBeInTheDocument();

		fireEvent.click(screen.getByRole("button", { name: "Open folder" }));
		await waitFor(() => expect(aoBridge.app.openMemoriesPath).toHaveBeenCalledWith(HOME));
	});

	it("reports a missing folder and does not replace it without a typed confirmation", async () => {
		const reason = `The Memories folder ${HOME} is not there. It may be on a drive that is not connected, or it may have been moved.`;
		const api = daemon(status({ state: "missing", stats: undefined, reason }));
		render(<MemoriesSection />);

		expect(await screen.findByText(reason)).toBeInTheDocument();
		expect(screen.getByTestId("memories-home")).toHaveTextContent(HOME);
		expect(screen.queryByRole("button", { name: "Open folder" })).not.toBeInTheDocument();

		const startOver = screen.getByRole("button", { name: "Choose a new folder…" });
		expect(startOver).toBeDisabled();
		fireEvent.change(screen.getByRole("textbox", { name: "Type new to confirm" }), { target: { value: "new" } });
		expect(startOver).toBeEnabled();
		// Even confirmed, a new store needs a folder the person picks; cancelling the picker creates nothing.
		fireEvent.click(startOver);
		await waitFor(() => expect(aoBridge.app.chooseDirectory).toHaveBeenCalled());
		expect(api.calls.some((call) => call.path === "/store/create")).toBe(false);
	});

	it("offers to copy earlier artifacts and reports the result", async () => {
		const api = daemon(status({ legacyArtifactSessions: 3 }));
		render(<MemoriesSection />);
		fireEvent.click(await screen.findByRole("button", { name: "Copy into Memories" }));
		await waitFor(() => expect(api.calls).toContainEqual({ method: "POST", path: "/import", body: undefined }));
		expect(await screen.findByText(/Import incomplete: 9 files copied, 1 already there, 4 versions, 2 share links. 1 could not be copied; see R.json./)).toBeInTheDocument();
	});
});
