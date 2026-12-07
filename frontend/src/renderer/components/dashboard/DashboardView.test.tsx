import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DASHBOARD_ASK_HEADER } from "../../lib/dashboard-ask";
import { DASHBOARD_WIDGETS_STORAGE_KEY, useDashboardWidgetsStore } from "../../stores/dashboard-widgets-store";
import { useUiStore } from "../../stores/ui-store";
import { DashboardView } from "./DashboardView";

const mocks = vi.hoisted(() => ({
	navigate: vi.fn(),
	workspaces: undefined as unknown,
	workspacesError: null as Error | null,
	automations: undefined as unknown,
	automationsError: null as Error | null,
	status: vi.fn(),
	list: vi.fn(),
	search: vi.fn(),
	openExternal: vi.fn(),
	availability: vi.fn(),
	sendLocalChat: vi.fn(),
}));

vi.mock("../NotificationCenter", () => ({ NotificationCenter: () => null }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => mocks.navigate }));
vi.mock("../../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ data: mocks.workspaces, error: mocks.workspacesError }),
}));
vi.mock("../../hooks/useAutomations", () => ({
	useAutomations: () => ({ data: mocks.automations, error: mocks.automationsError, isLoading: false }),
}));
// The schedule wording has its own tests beside the Automations page.
vi.mock("../AutomationsView", () => ({ useScheduleLabel: () => (rrule: string) => `schedule ${rrule}` }));
vi.mock("../../lib/memories-api", () => ({
	memoriesApi: {
		status: mocks.status,
		list: mocks.list,
		search: mocks.search,
		contentUrl: (id: string) => `memory://${id}`,
	},
}));
vi.mock("../../lib/bridge", () => ({ aoBridge: { app: { openExternal: mocks.openExternal } } }));
// The dashboard chat's only model: the endpoint and model linked to Local.
vi.mock("../../lib/dashboard-chat", async () => {
	const actual = await vi.importActual<typeof import("../../lib/dashboard-chat")>("../../lib/dashboard-chat");
	return {
		...actual,
		fetchLocalChatAvailability: mocks.availability,
		sendLocalChat: mocks.sendLocalChat,
	};
});

const pr = (number: number, overrides: Record<string, unknown> = {}) => ({
	url: `https://github.com/acme/app/pull/${number}`,
	number,
	state: "open",
	ci: "passing",
	review: "approved",
	mergeability: "mergeable",
	reviewComments: false,
	updatedAt: "2026-11-20T10:00:00Z",
	...overrides,
});

const session = (id: string, overrides: Record<string, unknown> = {}) => ({
	id,
	status: "working",
	kanbanColumn: "building",
	updatedAt: "2026-11-20T10:00:00Z",
	prs: [],
	...overrides,
});

const liveWorkspaces = [
	{
		id: "web",
		name: "Web app",
		sessions: [
			session("a", { title: "Add search", displayStatus: "Writing code" }),
			session("b", { title: "Fix login", kanbanColumn: "needs_review", status: "needs_input", prs: [pr(12, { review: "changes_requested" })] }),
		],
	},
	{ id: "api", name: "API", sessions: [session("c", { title: "Cache layer", kanbanColumn: "ready", prs: [pr(13)] })] },
];

const liveAutomations = [
	{ id: "one", displayName: "Morning digest", enabled: true, rrule: "FREQ=DAILY", nextRunAt: "2026-12-07T15:00:00Z", latestRun: { status: "completed" } },
	{ id: "two", displayName: "Weekly notes", enabled: false, rrule: "FREQ=WEEKLY", nextRunAt: "2026-12-08T15:00:00Z" },
	{ id: "three", displayName: "Nightly triage", enabled: true, rrule: "FREQ=DAILY", nextRunAt: "2026-12-07T09:00:00Z", latestRun: { status: "failed" } },
];

const readyStore = { state: "ready", homePath: "", reason: "", engine: { state: "not_installed" } };

function renderDashboard() {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return {
		client,
		...render(
			<QueryClientProvider client={client}>
				<DashboardView />
			</QueryClientProvider>,
		),
	};
}

/** The chat's composer, which the brief and the suggestions write into. */
const composer = () => screen.getByRole("textbox", { name: "Ask Blue Assistant" });
const askPanel = () => screen.getByRole("region", { name: "Ask about today" });

beforeEach(() => {
	window.localStorage.clear();
	useUiStore.setState({ newChatDraftRevision: 0, settingsModal: null });
	useDashboardWidgetsStore.getState().resetWidgets();
	window.localStorage.clear();
	mocks.navigate.mockReset();
	mocks.openExternal.mockReset();
	mocks.workspaces = liveWorkspaces;
	mocks.workspacesError = null;
	mocks.automations = liveAutomations;
	mocks.automationsError = null;
	mocks.status.mockReset().mockResolvedValue(readyStore);
	mocks.list.mockReset().mockResolvedValue([]);
	mocks.search.mockReset();
	mocks.availability.mockReset().mockResolvedValue({ linked: true, endpointName: "bionic", model: "qwen3-30b" });
	mocks.sendLocalChat.mockReset().mockResolvedValue({ reply: "Two workers need you.", model: "qwen3-30b", endpoint: "bionic" });
});

describe("DashboardView", () => {
	it("briefs the day from live workers, pull requests and automations", () => {
		renderDashboard();

		expect(screen.getByRole("heading", { level: 1, name: "Blue Assistant" })).toBeInTheDocument();
		expect(screen.getByText("3 active workers, 1 needs you, 2 open pull requests, and 2 automations enabled.")).toBeInTheDocument();

		const workers = screen.getByRole("region", { name: "Workers" });
		expect(within(workers).getByText("Add search")).toBeInTheDocument();
		// The worker that needs a person leads the list.
		expect(within(workers).getAllByRole("listitem")[0]).toHaveTextContent("Fix login");

		const reviews = screen.getByRole("region", { name: "Pull request reviews" });
		const rows = within(reviews).getAllByRole("listitem");
		expect(rows[0]).toHaveTextContent("#12");
		expect(rows[0]).toHaveTextContent("Changes requested");
		expect(rows[1]).toHaveTextContent("Ready to merge");

		const automations = screen.getByRole("region", { name: "Automations" });
		const scheduled = within(automations).getAllByRole("listitem");
		// Enabled ones by next run; the paused one last.
		expect(scheduled.map((row) => row.textContent)).toEqual([
			expect.stringContaining("Nightly triage"),
			expect.stringContaining("Morning digest"),
			expect.stringContaining("Weekly notes"),
		]);
		expect(scheduled[0]).toHaveTextContent("Failed");
		expect(scheduled[2]).toHaveTextContent("Paused");
	});

	it("says so when nothing is running", () => {
		mocks.workspaces = [];
		mocks.automations = [];
		renderDashboard();

		expect(screen.getByText("Nothing is running right now.")).toBeInTheDocument();
		expect(screen.getByText("No open pull requests.")).toBeInTheDocument();
		expect(screen.getByText("No automations yet")).toBeInTheDocument();
	});

	it("opens a worker and a pull request's worker through the session routes", async () => {
		const user = userEvent.setup();
		renderDashboard();

		await user.click(within(screen.getByRole("region", { name: "Workers" })).getByRole("button", { name: /Add search/ }));
		expect(mocks.navigate).toHaveBeenLastCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "web", sessionId: "a" },
		});

		await user.click(within(screen.getByRole("region", { name: "Pull request reviews" })).getByRole("button", { name: /#13/ }));
		expect(mocks.navigate).toHaveBeenLastCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "api", sessionId: "c" },
		});
	});

	it("puts the brief's question in the chat's composer without sending it", async () => {
		const user = userEvent.setup();
		renderDashboard();
		await waitFor(() => expect(composer()).toBeInTheDocument());

		await user.click(screen.getByRole("button", { name: "Ask about today" }));

		expect(composer()).toHaveValue("What should I know about today?");
		expect(composer()).toHaveFocus();
		// Only an explicit send reaches the model, and the page never navigates away.
		expect(mocks.sendLocalChat).not.toHaveBeenCalled();
		expect(mocks.navigate).not.toHaveBeenCalled();
	});

	it("puts a suggested prompt in the same composer, also without sending it", async () => {
		const user = userEvent.setup();
		renderDashboard();
		await waitFor(() => expect(composer()).toBeInTheDocument());

		await user.click(screen.getByRole("button", { name: "Plan my day" }));

		expect(composer()).toHaveValue("Plan my day");
		expect(composer()).toHaveFocus();
		expect(mocks.sendLocalChat).not.toHaveBeenCalled();

		// A second suggestion replaces the first rather than stacking on it.
		await user.click(screen.getByRole("button", { name: "Which reviews come first?" }));
		expect(composer()).toHaveValue("Which reviews come first?");
	});

	it("answers in the panel, carrying the day's counts and no names", async () => {
		const user = userEvent.setup();
		renderDashboard();
		await waitFor(() => expect(composer()).toBeInTheDocument());

		const send = screen.getByRole("button", { name: "Send" });
		expect(send).toBeDisabled();
		await user.click(screen.getByRole("button", { name: "Ask about today" }));
		await user.click(send);

		expect(await within(askPanel()).findByText("Two workers need you.")).toBeInTheDocument();
		const [messages] = mocks.sendLocalChat.mock.calls[0] as [Array<{ role: string; content: string }>];
		expect(messages.map((message) => message.role)).toEqual(["system", "user"]);
		expect(messages[0].content).toContain(DASHBOARD_ASK_HEADER);
		expect(messages[0].content).toContain("- Active workers: 3 across 2 projects");
		expect(messages[0].content).toContain("- Open pull requests: 2 (changes requested 1,");
		expect(messages[0].content).toContain("- Automations: 2 enabled, 1 paused, 1 with a failed last run");
		expect(messages[1].content).toBe("What should I know about today?");
		// Titles, project names, pull request addresses and automation names stay on the page.
		const sent = JSON.stringify(messages);
		for (const secret of ["Add search", "Fix login", "Cache layer", "Web app", "API", "github.com", "Morning digest"]) {
			expect(sent).not.toContain(secret);
		}
		// The composer empties and is ready for the follow-up.
		expect(composer()).toHaveValue("");
	});

	it("carries the conversation into a follow-up, with the day's counts still above it", async () => {
		const user = userEvent.setup();
		renderDashboard();
		await waitFor(() => expect(composer()).toBeInTheDocument());

		await user.type(composer(), "What needs my attention?");
		await user.click(screen.getByRole("button", { name: "Send" }));
		expect(await within(askPanel()).findByText("Two workers need you.")).toBeInTheDocument();

		mocks.sendLocalChat.mockResolvedValue({ reply: "Start with Fix login.", model: "qwen3-30b", endpoint: "bionic" });
		await user.type(composer(), "Which one first?");
		await user.click(screen.getByRole("button", { name: "Send" }));
		expect(await within(askPanel()).findByText("Start with Fix login.")).toBeInTheDocument();

		const [messages] = mocks.sendLocalChat.mock.calls[1] as [Array<{ role: string; content: string }>];
		expect(messages.map((message) => message.role)).toEqual(["system", "user", "assistant", "user"]);
		expect(messages[0].content).toContain(DASHBOARD_ASK_HEADER);
		expect(messages[1].content).toBe("What needs my attention?");
		expect(messages[2].content).toBe("Two workers need you.");
		expect(messages[3].content).toBe("Which one first?");
		// Both turns stay readable in the panel.
		expect(within(askPanel()).getByText("What needs my attention?")).toBeInTheDocument();
	});

	it("names the linked endpoint and model that answered, and offers no other agent", async () => {
		renderDashboard();

		expect(await within(askPanel()).findByText("bionic · qwen3-30b")).toBeInTheDocument();
		// No agent, model or account picker: this surface has exactly one model.
		expect(within(askPanel()).queryByRole("combobox")).not.toBeInTheDocument();
		for (const other of ["Claude", "Codex", "Cursor", "Cloud", "Gemini"]) {
			expect(within(askPanel()).queryByText(new RegExp(other, "i"))).not.toBeInTheDocument();
		}
	});

	it("says what to link when no local model is linked, and asks nothing", async () => {
		const user = userEvent.setup();
		mocks.availability.mockResolvedValue({ linked: false });
		renderDashboard();

		expect(await within(askPanel()).findByText(/Link a local endpoint and model/)).toBeInTheDocument();
		// Nothing to type into, and no fallback was asked.
		expect(screen.queryByRole("textbox", { name: "Ask Blue Assistant" })).not.toBeInTheDocument();
		expect(mocks.sendLocalChat).not.toHaveBeenCalled();

		await user.click(within(askPanel()).getByRole("button", { name: "Open Local settings" }));
		expect(useUiStore.getState().settingsModal).toMatchObject({ section: "harness", harnessView: "local" });
	});

	it("does not claim a model is ready when the link could not be read", async () => {
		mocks.availability.mockRejectedValue(new Error("daemon down"));
		renderDashboard();

		expect(await within(askPanel()).findByText("The linked local model could not be read.")).toBeInTheDocument();
		expect(screen.queryByRole("textbox", { name: "Ask Blue Assistant" })).not.toBeInTheDocument();
	});

	it("reports an endpoint that will not answer, and tries the same question again", async () => {
		const user = userEvent.setup();
		mocks.sendLocalChat.mockRejectedValue({ reason: "unreachable", detail: "connection refused" });
		renderDashboard();
		await waitFor(() => expect(composer()).toBeInTheDocument());

		await user.type(composer(), "What needs my attention?");
		await user.click(screen.getByRole("button", { name: "Send" }));

		const failure = await within(askPanel()).findByText(/did not answer\. connection refused/);
		expect(failure).toHaveAttribute("role", "alert");

		mocks.sendLocalChat.mockResolvedValue({ reply: "Two workers need you.", model: "qwen3-30b", endpoint: "bionic" });
		await user.click(within(askPanel()).getByRole("button", { name: "Try again" }));

		expect(await within(askPanel()).findByText("Two workers need you.")).toBeInTheDocument();
		// The question is asked once more, not twice over.
		const [messages] = mocks.sendLocalChat.mock.calls[1] as [Array<{ role: string; content: string }>];
		expect(messages.filter((message) => message.role === "user")).toHaveLength(1);
	});

	it("keeps the answers it already gave when the link goes away mid-conversation", async () => {
		const user = userEvent.setup();
		renderDashboard();
		await waitFor(() => expect(composer()).toBeInTheDocument());

		await user.type(composer(), "What needs my attention?");
		await user.click(screen.getByRole("button", { name: "Send" }));
		expect(await within(askPanel()).findByText("Two workers need you.")).toBeInTheDocument();

		// The endpoint is unlinked in Settings while the chat is open.
		mocks.availability.mockResolvedValue({ linked: false });
		mocks.sendLocalChat.mockRejectedValue({ reason: "not_linked", detail: "local harness is not linked" });
		await user.type(composer(), "Which one first?");
		await user.click(screen.getByRole("button", { name: "Send" }));

		expect(await within(askPanel()).findByText(/Link a local endpoint and model/)).toBeInTheDocument();
		// The turns already answered are still readable; only the next one is lost.
		expect(within(askPanel()).getByText("Two workers need you.")).toBeInTheDocument();
		expect(within(askPanel()).getByText("What needs my attention?")).toBeInTheDocument();
		expect(screen.queryByRole("textbox", { name: "Ask Blue Assistant" })).not.toBeInTheDocument();
	});

	it("reports the workspace list it could not read instead of showing zeroes", async () => {
		const user = userEvent.setup();
		mocks.workspaces = undefined;
		mocks.workspacesError = new Error("offline");
		mocks.automations = undefined;
		mocks.automationsError = new Error("offline");
		renderDashboard();

		expect(screen.getByText("Workers could not be loaded.")).toHaveAttribute("role", "alert");
		expect(screen.getByText("Pull requests could not be loaded.")).toBeInTheDocument();
		expect(screen.getByText("Automations could not be loaded.")).toBeInTheDocument();
		// The brief must not call a day it cannot see quiet.
		expect(screen.getByText("Today's work could not be read.")).toBeInTheDocument();
		expect(screen.queryByText("Nothing is running right now.")).not.toBeInTheDocument();

		await waitFor(() => expect(composer()).toBeInTheDocument());
		await user.click(screen.getByRole("button", { name: "Ask about today" }));
		await user.click(screen.getByRole("button", { name: "Send" }));

		await waitFor(() => expect(mocks.sendLocalChat).toHaveBeenCalled());
		const [messages] = mocks.sendLocalChat.mock.calls[0] as [Array<{ role: string; content: string }>];
		const context = messages[0].content;
		expect(context).toContain("- Workers: could not be read just now");
		expect(context).toContain("- Pull requests: could not be read just now");
		// No zero may reach the model as if it were known.
		expect(context).not.toContain("Active workers: 0");
		expect(context).not.toContain("Open pull requests: 0");
		expect(context).not.toContain("Automations:");
	});

	it("waits for the workspace list rather than showing it as empty", () => {
		mocks.workspaces = undefined;
		mocks.workspacesError = null;
		mocks.automations = undefined;
		renderDashboard();

		expect(screen.getByText("Reading today's work…")).toBeInTheDocument();
		expect(within(screen.getByRole("region", { name: "Workers" })).getByText("Loading…")).toBeInTheDocument();
		expect(screen.queryByText("Workers could not be loaded.")).not.toBeInTheDocument();
	});

	it("briefs what it does know when only part of the day could be read", () => {
		mocks.workspaces = undefined;
		mocks.workspacesError = new Error("offline");
		renderDashboard();

		// Automations answered, so the brief reports them rather than going quiet.
		expect(screen.getByText("2 automations enabled.")).toBeInTheDocument();
		expect(screen.queryByText("Nothing is running right now.")).not.toBeInTheDocument();
	});

	describe("Your widgets", () => {
		const WIDGETS = ["Workers", "Pull request reviews", "Automations", "Memories"];

		/** The widget regions in the order they are laid out on the page. */
		const widgetNames = () =>
			screen
				.getAllByRole("region")
				.map((region) => {
					const labelledBy = region.getAttribute("aria-labelledby");
					const label = labelledBy ? document.getElementById(labelledBy)?.textContent : region.getAttribute("aria-label");
					return (label ?? "").trim();
				})
				.filter((name) => WIDGETS.includes(name));

		it("shows every widget in the shipped order until a preference says otherwise", () => {
			renderDashboard();
			expect(widgetNames()).toEqual(["Workers", "Pull request reviews", "Automations", "Memories"]);
			// The list of widgets is not in the way until it is asked for.
			expect(screen.queryByRole("list", { name: "Widgets" })).not.toBeInTheDocument();
		});

		it("hides a widget and shows it again, and keeps the choice across a restart", async () => {
			const user = userEvent.setup();
			const { unmount } = renderDashboard();

			await user.click(screen.getByRole("button", { name: "Customize" }));
			const toggle = screen.getByRole("switch", { name: "Automations" });
			expect(toggle).toBeChecked();
			await user.click(toggle);

			expect(widgetNames()).toEqual(["Workers", "Pull request reviews", "Memories"]);
			expect(screen.queryByRole("region", { name: "Automations" })).not.toBeInTheDocument();

			// A restart reads the saved preference rather than starting over.
			expect(window.localStorage.getItem(DASHBOARD_WIDGETS_STORAGE_KEY)).toContain("automations");
			unmount();
			renderDashboard();
			expect(widgetNames()).toEqual(["Workers", "Pull request reviews", "Memories"]);

			await user.click(screen.getByRole("button", { name: "Customize" }));
			await user.click(screen.getByRole("switch", { name: "Automations" }));
			expect(widgetNames()).toEqual(["Workers", "Pull request reviews", "Automations", "Memories"]);
		});

		it("reorders a widget from the keyboard, and keeps the order across a restart", async () => {
			const user = userEvent.setup();
			const { unmount } = renderDashboard();

			await user.click(screen.getByRole("button", { name: "Customize" }));
			await user.click(screen.getByRole("button", { name: "Move Memories up" }));
			await user.click(screen.getByRole("button", { name: "Move Memories up" }));

			expect(widgetNames()).toEqual(["Workers", "Memories", "Pull request reviews", "Automations"]);

			unmount();
			renderDashboard();
			expect(widgetNames()).toEqual(["Workers", "Memories", "Pull request reviews", "Automations"]);
		});

		it("cannot move the first widget up or the last one down", async () => {
			const user = userEvent.setup();
			renderDashboard();

			await user.click(screen.getByRole("button", { name: "Customize" }));
			expect(screen.getByRole("button", { name: "Move Workers up" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Move Memories down" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Move Workers down" })).toBeEnabled();
		});

		it("says so when every widget is hidden, and resets back to the default", async () => {
			const user = userEvent.setup();
			renderDashboard();

			await user.click(screen.getByRole("button", { name: "Customize" }));
			for (const name of WIDGETS) {
				await user.click(screen.getByRole("switch", { name }));
			}

			expect(widgetNames()).toEqual([]);
			expect(screen.getByText("Every widget is hidden.")).toBeInTheDocument();
			// The chat is not a widget, so it is still there to ask in.
			expect(askPanel()).toBeInTheDocument();

			await user.click(screen.getByRole("button", { name: "Reset to default" }));
			expect(widgetNames()).toEqual(["Workers", "Pull request reviews", "Automations", "Memories"]);
			// Nothing is left to reset, so the action goes away.
			expect(screen.queryByRole("button", { name: "Reset to default" })).not.toBeInTheDocument();
		});
	});

	describe("Memories", () => {
		it("searches by words when meaning search is not set up, and opens a result", async () => {
			const user = userEvent.setup();
			mocks.search.mockResolvedValue({
				keyword: [{ memoryId: "m1", attachmentId: "f1", title: "Release notes", relPath: "notes.md", snippet: "ship the cache" }],
				semantic: [],
				semanticAvailable: false,
			});
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });

			await user.type(await within(memories).findByRole("searchbox", { name: "Search memories" }), "cache");
			await user.click(within(memories).getByRole("button", { name: "Search" }));

			expect(mocks.search).toHaveBeenCalledWith("cache");
			expect(await within(memories).findByText("Matches by words.")).toBeInTheDocument();
			await user.click(within(memories).getByRole("button", { name: /Release notes/ }));
			expect(mocks.openExternal).toHaveBeenCalledWith("memory://f1");
		});

		it("puts meaning matches first when that search is running, without repeating a file", async () => {
			const user = userEvent.setup();
			mocks.search.mockResolvedValue({
				keyword: [
					{ memoryId: "m1", attachmentId: "f1", title: "Release notes", relPath: "notes.md", snippet: "" },
					{ memoryId: "m2", attachmentId: "f2", title: "Cache design", relPath: "design.md", snippet: "" },
				],
				semantic: [{ memoryId: "m2", attachmentId: "f2", title: "Cache design", relPath: "design.md", snippet: "" }],
				semanticAvailable: true,
			});
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });

			await user.type(await within(memories).findByRole("searchbox"), "cache");
			await user.click(within(memories).getByRole("button", { name: "Search" }));

			expect(await within(memories).findByText("Matches by words and by meaning.")).toBeInTheDocument();
			expect(within(memories).getAllByRole("listitem").map((row) => row.textContent)).toEqual([
				expect.stringContaining("Cache design"),
				expect.stringContaining("Release notes"),
			]);
		});

		it("lists the newest memories before a search", async () => {
			mocks.list.mockResolvedValue([
				{ id: "old", title: "Older plan", updatedAt: "2026-11-01T10:00:00Z", attachments: [] },
				{ id: "new", title: "Newer plan", updatedAt: "2026-12-01T10:00:00Z", attachments: [{ id: "f9" }] },
			]);
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });

			await waitFor(() => expect(within(memories).getAllByRole("listitem")).toHaveLength(2));
			expect(within(memories).getAllByRole("listitem")[0]).toHaveTextContent("Newer plan");
			// A memory with no file has nothing to open.
			expect(within(memories).queryByRole("button", { name: /Older plan/ })).not.toBeInTheDocument();
		});

		it("offers no search, and creates nothing, when no folder has been chosen", async () => {
			const user = userEvent.setup();
			mocks.status.mockResolvedValue({ ...readyStore, state: "unconfigured" });
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });

			expect(await within(memories).findByText(/Choose a Memories folder in Settings/)).toBeInTheDocument();
			expect(within(memories).queryByRole("searchbox")).not.toBeInTheDocument();
			expect(mocks.list).not.toHaveBeenCalled();

			await user.click(within(memories).getByRole("button", { name: "Manage" }));
			expect(useUiStore.getState().settingsModal).toMatchObject({ section: "memories" });
		});

		it("picks up a store created in Settings once that dialog closes", async () => {
			const user = userEvent.setup();
			mocks.status.mockResolvedValue({ ...readyStore, state: "unconfigured" });
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });
			expect(await within(memories).findByText(/Choose a Memories folder in Settings/)).toBeInTheDocument();

			// Settings is a dialog over this page, so the widget is never remounted.
			await user.click(within(memories).getByRole("button", { name: "Manage" }));
			mocks.status.mockResolvedValue(readyStore);
			act(() => useUiStore.getState().closeSettings());

			expect(await within(memories).findByRole("searchbox", { name: "Search memories" })).toBeInTheDocument();
			expect(within(memories).queryByText(/Choose a Memories folder in Settings/)).not.toBeInTheDocument();
		});

		it("drops results that belong to a store the person has since replaced", async () => {
			const user = userEvent.setup();
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-one" });
			mocks.search.mockResolvedValue({
				keyword: [{ memoryId: "m1", attachmentId: "f1", title: "Release notes", relPath: "notes.md", snippet: "" }],
				semantic: [],
				semanticAvailable: false,
			});
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });

			await user.type(await within(memories).findByRole("searchbox"), "cache");
			await user.click(within(memories).getByRole("button", { name: "Search" }));
			expect(await within(memories).findByText(/Release notes/)).toBeInTheDocument();

			// Another folder is chosen in Settings: those hits open files this store
			// does not have, so they must not survive the switch.
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-two" });
			act(() => useUiStore.getState().openGlobalSettings("memories"));
			act(() => useUiStore.getState().closeSettings());

			await waitFor(() => expect(within(memories).queryByText(/Release notes/)).not.toBeInTheDocument());
			expect(within(memories).queryByText("Matches by words.")).not.toBeInTheDocument();
		});

		it("ignores a search that was answered after the store changed", async () => {
			const user = userEvent.setup();
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-one" });
			let answer: (value: unknown) => void = () => undefined;
			mocks.search.mockReturnValue(new Promise((resolve) => {
				answer = resolve;
			}));
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });

			await user.type(await within(memories).findByRole("searchbox"), "cache");
			await user.click(within(memories).getByRole("button", { name: "Search" }));

			// The folder changes while that search is still in flight.
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-two" });
			act(() => useUiStore.getState().openGlobalSettings("memories"));
			act(() => useUiStore.getState().closeSettings());
			await waitFor(() => expect(mocks.status).toHaveBeenCalledTimes(2));

			await act(async () => {
				answer({
					keyword: [{ memoryId: "m1", attachmentId: "f1", title: "Release notes", relPath: "notes.md", snippet: "" }],
					semantic: [],
					semanticAvailable: false,
				});
			});

			// The late answer belongs to the previous store, so it is not shown.
			expect(within(memories).queryByText(/Release notes/)).not.toBeInTheDocument();
		});

		it("never shows one store's recent rows while another store is on screen", async () => {
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-one", homePath: "C:/one" });
			mocks.list.mockResolvedValue([{ id: "a1", title: "Store one note", updatedAt: "2026-12-01T10:00:00Z", attachments: [{ id: "f1" }] }]);
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });
			expect(await within(memories).findByRole("button", { name: /Store one note/ })).toBeInTheDocument();

			// Settings points the widget at a different folder. Store one's rows open
			// files this store does not have, so they must not be served from cache.
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-two", homePath: "C:/two" });
			let listTwo: (value: unknown) => void = () => undefined;
			mocks.list.mockReturnValue(new Promise((resolve) => {
				listTwo = resolve;
			}));
			act(() => useUiStore.getState().openGlobalSettings("memories"));
			act(() => useUiStore.getState().closeSettings());

			// While store two is still being read, nothing of store one is offered.
			await waitFor(() => expect(within(memories).queryByText("Store one note")).not.toBeInTheDocument());
			expect(within(memories).queryByRole("button", { name: /Store one note/ })).not.toBeInTheDocument();
			expect(within(memories).queryByText("No memories yet.")).not.toBeInTheDocument();

			await act(async () => {
				listTwo([{ id: "b1", title: "Store two note", updatedAt: "2026-12-02T10:00:00Z", attachments: [{ id: "f2" }] }]);
			});
			expect(await within(memories).findByRole("button", { name: /Store two note/ })).toBeInTheDocument();
			expect(within(memories).queryByText("Store one note")).not.toBeInTheDocument();
		});

		it("offers no rows from the previous store when the new one cannot be listed", async () => {
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-one", homePath: "C:/one" });
			mocks.list.mockResolvedValue([{ id: "a1", title: "Store one note", updatedAt: "2026-12-01T10:00:00Z", attachments: [{ id: "f1" }] }]);
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });
			expect(await within(memories).findByRole("button", { name: /Store one note/ })).toBeInTheDocument();

			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-two", homePath: "C:/two" });
			mocks.list.mockRejectedValue(new Error("unreachable"));
			act(() => useUiStore.getState().openGlobalSettings("memories"));
			act(() => useUiStore.getState().closeSettings());

			expect(await within(memories).findByText("Memories can't be reached right now.")).toBeInTheDocument();
			expect(within(memories).queryByText("Store one note")).not.toBeInTheDocument();
		});

		it("does not serve one store's rows for another when the status alone is re-read", async () => {
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-one", homePath: "C:/one" });
			mocks.list.mockResolvedValue([{ id: "a1", title: "Store one note", updatedAt: "2026-12-01T10:00:00Z", attachments: [{ id: "f1" }] }]);
			const { client } = renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });
			expect(await within(memories).findByRole("button", { name: /Store one note/ })).toBeInTheDocument();

			// The store can change without the settings dialog: a refocus or an
			// expired stale time re-reads the status on its own. The recent list must
			// not keep answering for the store it was read from.
			mocks.status.mockResolvedValue({ ...readyStore, storeId: "store-two", homePath: "C:/two" });
			let listTwo: (value: unknown) => void = () => undefined;
			mocks.list.mockReturnValue(new Promise((resolve) => {
				listTwo = resolve;
			}));
			await act(async () => {
				await client.invalidateQueries({ queryKey: ["dashboard", "memories", "status"] });
			});

			await waitFor(() => expect(within(memories).queryByText("Store one note")).not.toBeInTheDocument());
			expect(within(memories).queryByRole("button", { name: /Store one note/ })).not.toBeInTheDocument();

			await act(async () => {
				listTwo([{ id: "b1", title: "Store two note", updatedAt: "2026-12-02T10:00:00Z", attachments: [{ id: "f2" }] }]);
			});
			expect(await within(memories).findByRole("button", { name: /Store two note/ })).toBeInTheDocument();
		});

		it("re-reads a store it returns to instead of serving what it last held", async () => {
			// The store the daemon would answer for right now; `list` is not scoped
			// to one, so it always answers for whichever store is current.
			let current = "A";
			const rows: Record<string, Array<Record<string, unknown>>> = {
				A: [{ id: "a1", title: "Store A note", updatedAt: "2026-12-01T10:00:00Z", attachments: [{ id: "fa" }] }],
				B: [{ id: "b1", title: "Store B note", updatedAt: "2026-12-02T10:00:00Z", attachments: [{ id: "fb" }] }],
			};
			const pending: Array<(value: unknown) => void> = [];
			let holdList = false;
			mocks.status.mockImplementation(async () => ({ ...readyStore, storeId: `store-${current}`, homePath: `C:/${current}` }));
			mocks.list.mockImplementation(() =>
				holdList ? new Promise((resolve) => pending.push(resolve)) : Promise.resolve(rows[current]),
			);
			const memories = (() => {
				renderDashboard();
				return screen.getByRole("region", { name: "Memories" });
			})();
			const switchStore = async (to: string) => {
				current = to;
				act(() => useUiStore.getState().openGlobalSettings("memories"));
				act(() => useUiStore.getState().closeSettings());
			};

			expect(await within(memories).findByRole("button", { name: /Store A note/ })).toBeInTheDocument();

			// A → B, with B's list still in flight.
			holdList = true;
			await switchStore("B");
			await waitFor(() => expect(within(memories).queryByText("Store A note")).not.toBeInTheDocument());
			expect(within(memories).queryByText("Store B note")).not.toBeInTheDocument();
			await act(async () => {
				pending.splice(0).forEach((resolve) => resolve(rows.B));
			});
			holdList = false;
			expect(await within(memories).findByRole("button", { name: /Store B note/ })).toBeInTheDocument();

			// B → A again: A's rows must be read afresh, never B's left in its place.
			holdList = true;
			await switchStore("A");
			await waitFor(() => expect(within(memories).queryByText("Store B note")).not.toBeInTheDocument());
			expect(within(memories).queryByText("Store A note")).not.toBeInTheDocument();
			await act(async () => {
				pending.splice(0).forEach((resolve) => resolve(rows.A));
			});
			expect(await within(memories).findByRole("button", { name: /Store A note/ })).toBeInTheDocument();
			expect(within(memories).queryByText("Store B note")).not.toBeInTheDocument();
		});

		it("keeps the previous store's rows away even when the new store's list fails", async () => {
			let current = "A";
			mocks.status.mockImplementation(async () => ({ ...readyStore, storeId: `store-${current}`, homePath: `C:/${current}` }));
			mocks.list.mockImplementation(() =>
				current === "A"
					? Promise.resolve([{ id: "a1", title: "Store A note", updatedAt: "2026-12-01T10:00:00Z", attachments: [{ id: "fa" }] }])
					: Promise.reject(new Error("unreachable")),
			);
			renderDashboard();
			const memories = screen.getByRole("region", { name: "Memories" });
			expect(await within(memories).findByRole("button", { name: /Store A note/ })).toBeInTheDocument();

			current = "B";
			act(() => useUiStore.getState().openGlobalSettings("memories"));
			act(() => useUiStore.getState().closeSettings());

			expect(await within(memories).findByText("Memories can't be reached right now.")).toBeInTheDocument();
			expect(within(memories).queryByText("Store A note")).not.toBeInTheDocument();

			// Back to A: the failure does not stick, and A is read again.
			current = "A";
			act(() => useUiStore.getState().openGlobalSettings("memories"));
			act(() => useUiStore.getState().closeSettings());
			expect(await within(memories).findByRole("button", { name: /Store A note/ })).toBeInTheDocument();
		});

		it("says why a folder that cannot be reached is unavailable", async () => {
			mocks.status.mockResolvedValue({ ...readyStore, state: "missing", reason: "The Memories folder is not where it was." });
			renderDashboard();

			expect(await screen.findByText("The Memories folder is not where it was.")).toBeInTheDocument();
		});
	});
});
