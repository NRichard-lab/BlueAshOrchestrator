import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { CHAT_SWITCH_TARGETS, TERMINAL_SWITCH_TARGETS } from "../../lib/agent-switch-targets";
import { LocalProvidersSection } from "./LocalProvidersSection";

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

it("updates Local Models settings and a write-only endpoint key", async () => {
	let apiKeyStored = true;
	const settings = {
		instructions: "compact", instructionsLevels: ["compact", "standard", "none"],
		readiness: { state: "configured", chatModels: 1, reachable: 1, verifiedModels: ["lab/org/model"] },
	};
	const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
		if (url.endsWith("/local-models/settings")) {
			if (init?.method === "PUT") Object.assign(settings, JSON.parse(String(init.body)));
			return Response.json(settings);
		}
		if (url.endsWith("/local-providers/lab/key")) {
			apiKeyStored = init?.method === "PUT";
			return Response.json({ name: "lab", hasApiKey: apiKeyStored });
		}
		return Response.json({
			presets: [], notes: null,
			endpoints: [{
				name: "lab", baseUrl: "http://127.0.0.1:1234", kind: "ollama", reachable: true,
				hasApiKey: apiKeyStored, models: ["org/model"],
				modelInfo: [{
					id: "lab/org/model", model: "org/model", verified: true,
					context: { source: "override", value: 16384 },
					tools: { source: "assumed", value: false }, vision: { source: "detected", value: false },
					thinking: { source: "observed", value: true },
				}],
			}],
		});
	});
	vi.stubGlobal("fetch", fetcher);
	render(<LocalProvidersSection />);
	await screen.findByText("org/model", { exact: false });
	expect(screen.getByText("Chat only (assumed)")).toBeInTheDocument();
	expect(screen.getByText("Thinking (observed)")).toBeInTheDocument();
	expect(screen.getByText(/16,384 context tokens.*override/)).toBeInTheDocument();
	const input = screen.getByLabelText("API key for lab");
	expect(input).toHaveValue("");
	expect(input).toHaveAttribute("placeholder", "Key stored");
	const user = userEvent.setup();
	await user.click(screen.getByRole("button", { name: "Default model" }));
	await user.click(screen.getByRole("menuitem", { name: "lab/org/model" }));
	await waitFor(() => expect(settings).toHaveProperty("default", "lab/org/model"));
	await user.click(screen.getByRole("button", { name: "Standing instructions" }));
	await user.click(screen.getByRole("menuitem", { name: "Standard" }));
	await waitFor(() => expect(settings.instructions).toBe("standard"));
	await user.type(input, "fixture-key");
	await user.click(screen.getByRole("button", { name: "Save key" }));
	await waitFor(() => expect(input).toHaveValue(""));
	expect(fetcher.mock.calls.some(([url, init]) => url.endsWith("/lab/key") && init?.method === "PUT"
		&& init.body === '{"apiKey":"fixture-key"}')).toBe(true);
	await user.click(screen.getByRole("button", { name: "Clear key" }));
	await waitFor(() => expect(input).toHaveAttribute("placeholder", "Optional API key"));
	expect(fetcher.mock.calls.some(([url, init]) => url.endsWith("/lab/key") && init?.method === "DELETE")).toBe(true);
	expect(fetcher.mock.calls.every(([url]) => !url.includes("/chat") && !url.includes("/generate"))).toBe(true);
});

it("offers Local Models only in the Chat switch picker", () => {
	expect(CHAT_SWITCH_TARGETS).toContain("local-models");
	expect(TERMINAL_SWITCH_TARGETS).not.toContain("local-models");
});
