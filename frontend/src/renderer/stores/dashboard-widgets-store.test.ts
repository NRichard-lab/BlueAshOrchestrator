import { beforeEach, describe, expect, it, vi } from "vitest";

type StoreModule = typeof import("./dashboard-widgets-store");

/**
 * A fresh renderer: the module is re-imported, so it reads localStorage from
 * scratch the way it does when the app starts again. Nothing here re-implements
 * the module's own reconciliation — a restart test that did would only test
 * itself.
 */
async function start(): Promise<StoreModule> {
	vi.resetModules();
	return import("./dashboard-widgets-store");
}

let mod: StoreModule;
const store = () => mod.useDashboardWidgetsStore.getState();
const shipped = () => [...mod.DASHBOARD_WIDGET_IDS];

beforeEach(async () => {
	window.localStorage.clear();
	mod = await start();
});

describe("dashboard widgets store", () => {
	it("starts with every widget shown, in the shipped order", () => {
		expect(store().order).toEqual(shipped());
		expect(store().hidden).toEqual([]);
		expect(store().visibleOrder()).toEqual(shipped());
	});

	it("hides and shows a widget, and leaves the order alone", () => {
		store().setHidden("reviews", true);
		expect(store().isHidden("reviews")).toBe(true);
		expect(store().visibleOrder()).toEqual(["workers", "automations", "memories"]);
		// The hidden widget keeps its place, so showing it again does not move it.
		expect(store().order).toEqual(shipped());

		store().setHidden("reviews", false);
		expect(store().visibleOrder()).toEqual(shipped());
	});

	it("moves a widget one place, and stops at either end", () => {
		store().moveWidget("automations", -1);
		expect(store().order).toEqual(["workers", "automations", "reviews", "memories"]);

		// Already first, and already last: neither moves.
		store().moveWidget("workers", -1);
		expect(store().order).toEqual(["workers", "automations", "reviews", "memories"]);
		store().moveWidget("memories", 1);
		expect(store().order).toEqual(["workers", "automations", "reviews", "memories"]);

		store().moveWidget("workers", 1);
		expect(store().order).toEqual(["automations", "workers", "reviews", "memories"]);
	});

	it("drops a widget on an index, clamping to the list", () => {
		store().reorderWidget("memories", 0);
		expect(store().order).toEqual(["memories", "workers", "reviews", "automations"]);

		store().reorderWidget("memories", 99);
		expect(store().order).toEqual(["workers", "reviews", "automations", "memories"]);
	});

	it("keeps visibility and order across a restart", async () => {
		store().setHidden("automations", true);
		store().moveWidget("memories", -1);
		const order = store().order;
		const hidden = store().hidden;

		mod = await start();

		expect(store().order).toEqual(order);
		expect(store().hidden).toEqual(hidden);
		expect(store().visibleOrder()).not.toContain("automations");
	});

	it("shows a widget an older preference never heard of, rather than hiding it", async () => {
		window.localStorage.setItem(
			mod.DASHBOARD_WIDGETS_STORAGE_KEY,
			JSON.stringify({ order: ["reviews", "workers"], hidden: [] }),
		);
		mod = await start();

		// The saved pair keeps its order; the rest follow in the shipped order.
		expect(store().order).toEqual(["reviews", "workers", "automations", "memories"]);
		expect(store().visibleOrder()).toEqual(["reviews", "workers", "automations", "memories"]);
	});

	it("ignores ids and shapes it does not recognize", async () => {
		window.localStorage.setItem(
			mod.DASHBOARD_WIDGETS_STORAGE_KEY,
			JSON.stringify({ order: ["gone", "reviews", 7], hidden: ["gone", "workers"] }),
		);
		mod = await start();

		expect(store().order).toEqual(["reviews", "workers", "automations", "memories"]);
		expect(store().hidden).toEqual(["workers"]);
	});

	it("keeps the dashboard when the saved preference is corrupt", async () => {
		window.localStorage.setItem(mod.DASHBOARD_WIDGETS_STORAGE_KEY, "{not json");
		mod = await start();

		expect(store().order).toEqual(shipped());
		expect(store().hidden).toEqual([]);
	});

	it("resets to every widget shown in the shipped order, and the reset survives a restart", async () => {
		store().setHidden("workers", true);
		store().moveWidget("memories", -1);

		store().resetWidgets();
		expect(store().order).toEqual(shipped());
		expect(store().hidden).toEqual([]);

		mod = await start();
		expect(store().order).toEqual(shipped());
		expect(store().hidden).toEqual([]);
	});
});
