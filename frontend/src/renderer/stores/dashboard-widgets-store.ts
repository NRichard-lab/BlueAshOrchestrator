import { create } from "zustand";

/**
 * Which dashboard widgets are shown, and in what order. Both survive a restart:
 * the renderer's localStorage lives under the app data directory, so these
 * preferences are AO state like any other.
 */

export const DASHBOARD_WIDGETS_STORAGE_KEY = "ao.dashboard.widgets";

/** Every widget "Your widgets" can show, in the order a fresh install uses. */
export const DASHBOARD_WIDGET_IDS = ["workers", "reviews", "automations", "memories"] as const;

export type DashboardWidgetId = (typeof DASHBOARD_WIDGET_IDS)[number];

function isWidgetId(value: unknown): value is DashboardWidgetId {
	return typeof value === "string" && (DASHBOARD_WIDGET_IDS as readonly string[]).includes(value);
}

interface StoredPreferences {
	order: DashboardWidgetId[];
	hidden: DashboardWidgetId[];
}

/**
 * A saved order is completed with any widget it does not mention, so a release
 * that adds a widget shows it rather than hiding it behind an old preference.
 * Unknown ids are dropped: they are widgets that no longer exist.
 */
function completeOrder(saved: readonly unknown[]): DashboardWidgetId[] {
	const known = saved.filter(isWidgetId);
	const seen = new Set(known);
	return [...new Set(known), ...DASHBOARD_WIDGET_IDS.filter((id) => !seen.has(id))];
}

function readStored(): StoredPreferences {
	const fallback: StoredPreferences = { order: [...DASHBOARD_WIDGET_IDS], hidden: [] };
	try {
		const raw: unknown = JSON.parse(window.localStorage.getItem(DASHBOARD_WIDGETS_STORAGE_KEY) ?? "null");
		if (!raw || typeof raw !== "object") return fallback;
		const { order, hidden } = raw as { order?: unknown; hidden?: unknown };
		return {
			order: completeOrder(Array.isArray(order) ? order : []),
			hidden: Array.isArray(hidden) ? [...new Set(hidden.filter(isWidgetId))] : [],
		};
	} catch {
		// A corrupt or unreadable preference is not worth losing the dashboard over.
		return fallback;
	}
}

interface DashboardWidgetsState extends StoredPreferences {
	/** The widgets to render, in order, with the hidden ones left out. */
	visibleOrder: () => DashboardWidgetId[];
	isHidden: (id: DashboardWidgetId) => boolean;
	setHidden: (id: DashboardWidgetId, hidden: boolean) => void;
	/** Moves a widget one place earlier or later. A no-op at either end. */
	moveWidget: (id: DashboardWidgetId, direction: -1 | 1) => void;
	/** Puts a widget at an index in the saved order, for a drag that lands. */
	reorderWidget: (id: DashboardWidgetId, toIndex: number) => void;
	/** Back to every widget shown, in the shipped order. */
	resetWidgets: () => void;
}

function persist(next: StoredPreferences): void {
	try {
		window.localStorage.setItem(DASHBOARD_WIDGETS_STORAGE_KEY, JSON.stringify(next));
	} catch {
		// A full or blocked store costs the preference, not the interaction.
	}
}

export const useDashboardWidgetsStore = create<DashboardWidgetsState>((set, get) => ({
	...readStored(),
	visibleOrder: () => {
		const { order, hidden } = get();
		return order.filter((id) => !hidden.includes(id));
	},
	isHidden: (id) => get().hidden.includes(id),
	setHidden: (id, hidden) =>
		set((state) => {
			if (state.hidden.includes(id) === hidden) return state;
			const next = hidden ? [...state.hidden, id] : state.hidden.filter((other) => other !== id);
			persist({ order: state.order, hidden: next });
			return { hidden: next };
		}),
	moveWidget: (id, direction) =>
		set((state) => {
			const from = state.order.indexOf(id);
			if (from === -1) return state;
			return moveTo(state, id, from + direction);
		}),
	reorderWidget: (id, toIndex) =>
		set((state) => {
			if (state.order.indexOf(id) === -1) return state;
			return moveTo(state, id, toIndex);
		}),
	resetWidgets: () =>
		set(() => {
			const next: StoredPreferences = { order: [...DASHBOARD_WIDGET_IDS], hidden: [] };
			persist(next);
			return next;
		}),
}));

/** Shared by the arrow keys and a dropped drag: both land a widget on an index. */
function moveTo(state: StoredPreferences, id: DashboardWidgetId, toIndex: number): Partial<DashboardWidgetsState> {
	const from = state.order.indexOf(id);
	const to = Math.max(0, Math.min(state.order.length - 1, toIndex));
	if (from === to) return {};
	const order = [...state.order];
	order.splice(from, 1);
	order.splice(to, 0, id);
	persist({ order, hidden: state.hidden });
	return { order };
}
