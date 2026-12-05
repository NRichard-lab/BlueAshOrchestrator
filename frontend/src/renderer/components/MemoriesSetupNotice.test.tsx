import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MemoriesStatus } from "../lib/memories-api";
import { useUiStore } from "../stores/ui-store";
import { MemoriesSetupNotice } from "./MemoriesSetupNotice";

const mocks = vi.hoisted(() => ({ status: vi.fn() }));
vi.mock("../lib/memories-api", async (original) => {
	const actual = await original<typeof import("../lib/memories-api")>();
	return { ...actual, memoriesApi: { ...actual.memoriesApi, status: mocks.status } };
});

function status(over: Partial<MemoriesStatus> = {}, engine: Partial<MemoriesStatus["engine"]> = {}): MemoriesStatus {
	return {
		state: "ready",
		homePath: "C:\\Users\\me\\AppData\\Local\\BlueAshAI\\Memories",
		storeId: "store-1",
		defaultHome: "C:\\Users\\me\\AppData\\Local\\BlueAshAI\\Memories",
		pointerLocation: "HKCU\\Software\\BlueAshAI\\Memories",
		readOnly: false,
		warnings: [],
		engine: { state: "not_installed", version: "1.3.1", runtimeDir: "", initialized: false, index: {}, log: "", ...engine },
		legacyArtifactSessions: 0,
		...over,
	};
}

function show() {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(<QueryClientProvider client={client}><MemoriesSetupNotice /></QueryClientProvider>);
}

describe("MemoriesSetupNotice", () => {
	beforeEach(() => {
		window.localStorage.clear();
		useUiStore.setState({ settingsModal: null });
	});
	afterEach(() => vi.clearAllMocks());

	it("offers search by meaning with what it needs, and opens Memories settings", async () => {
		mocks.status.mockResolvedValue(status());
		show();
		const notice = await screen.findByRole("status");
		expect(notice).toHaveTextContent("about 2 GB");
		expect(notice).toHaveTextContent("Python 3.11 or newer");
		expect(notice).toHaveTextContent("internet connection");
		await userEvent.click(screen.getByRole("button", { name: "Set up search" }));
		expect(useUiStore.getState().settingsModal).toMatchObject({ scope: "global", section: "memories" });
	});

	it("stays dismissed", async () => {
		mocks.status.mockResolvedValue(status());
		const first = show();
		await userEvent.click(await screen.findByRole("button", { name: "Dismiss" }));
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
		first.unmount();
		show();
		await vi.waitFor(() => expect(mocks.status).toHaveBeenCalledTimes(2));
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
	});

	it("says nothing once the search engine is installed", async () => {
		mocks.status.mockResolvedValue(status({}, { state: "running", initialized: true }));
		show();
		await vi.waitFor(() => expect(mocks.status).toHaveBeenCalled());
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
	});

	it("names a folder that is missing and cannot be dismissed", async () => {
		mocks.status.mockResolvedValue(status({ state: "missing", homePath: "E:\\Memories" }));
		show();
		const alert = await screen.findByRole("alert");
		expect(alert).toHaveTextContent("E:\\Memories");
		expect(screen.queryByRole("button", { name: "Dismiss" })).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Open Memories settings" }));
		expect(useUiStore.getState().settingsModal).toMatchObject({ scope: "global", section: "memories" });
	});

	it("asks for a folder when none has been chosen", async () => {
		mocks.status.mockResolvedValue(status({ state: "unconfigured", homePath: "" }));
		show();
		expect(await screen.findByRole("alert")).toHaveTextContent("Choose where to keep your memories");
	});

	it("shows nothing when the daemon cannot say", async () => {
		mocks.status.mockRejectedValue(new Error("offline"));
		show();
		await vi.waitFor(() => expect(mocks.status).toHaveBeenCalled());
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});
});
