import { useId } from "react";
import { useTranslation } from "react-i18next";
import { ArrowDown, ArrowUp } from "@/components/app-icons";
import type { MessageKey } from "../../i18n/messages";
import {
	DASHBOARD_WIDGET_IDS,
	useDashboardWidgetsStore,
	type DashboardWidgetId,
} from "../../stores/dashboard-widgets-store";
import { Button } from "../ui/button";
import { Label } from "../ui/label";
import { Switch } from "../ui/switch";

/** Each widget's name, from the heading the widget itself shows. */
const WIDGET_TITLES: Record<DashboardWidgetId, MessageKey> = {
	workers: "dashboard.workers.title",
	reviews: "dashboard.reviews.title",
	automations: "automations.title",
	memories: "artifacts.title",
};

export function widgetTitleKey(id: DashboardWidgetId): MessageKey {
	return WIDGET_TITLES[id];
}

/**
 * Which widgets the dashboard shows, and in what order. One shared list with
 * dividers rather than a card each: these are peer choices, scanned together.
 *
 * Order moves by button, not only by drag, so it is reachable from the keyboard
 * and announced: each row says where it sits and what moving it would do.
 */
export function WidgetPreferences() {
	const { t } = useTranslation();
	const groupId = useId();
	const order = useDashboardWidgetsStore((state) => state.order);
	const hidden = useDashboardWidgetsStore((state) => state.hidden);
	const setHidden = useDashboardWidgetsStore((state) => state.setHidden);
	const moveWidget = useDashboardWidgetsStore((state) => state.moveWidget);
	const resetWidgets = useDashboardWidgetsStore((state) => state.resetWidgets);

	const customized =
		hidden.length > 0 || order.some((id, index) => id !== DASHBOARD_WIDGET_IDS[index]);

	return (
		<div className="flex flex-col gap-2 rounded-lg bg-card p-2">
			<ul aria-label={t("dashboard.widgets.manageTitle")} className="flex flex-col divide-y divide-border">
				{order.map((id, index) => {
					const name = t(widgetTitleKey(id));
					const switchId = `${groupId}-${id}`;
					const isHidden = hidden.includes(id);
					return (
						<li key={id} className="flex min-h-9 items-center gap-2 px-2 py-1.5">
							<Label htmlFor={switchId} className="min-w-0 flex-1 truncate text-sm font-normal text-foreground">
								{name}
							</Label>
							<span className="flex shrink-0 items-center">
								<Button
									variant="quiet"
									size="icon-sm"
									aria-label={t("dashboard.widgets.moveUp", { name })}
									disabled={index === 0}
									onClick={() => moveWidget(id, -1)}
								>
									<ArrowUp aria-hidden="true" />
								</Button>
								<Button
									variant="quiet"
									size="icon-sm"
									aria-label={t("dashboard.widgets.moveDown", { name })}
									disabled={index === order.length - 1}
									onClick={() => moveWidget(id, 1)}
								>
									<ArrowDown aria-hidden="true" />
								</Button>
							</span>
							<Switch
								id={switchId}
								className="shrink-0"
								checked={!isHidden}
								onCheckedChange={(checked) => setHidden(id, !checked)}
							/>
						</li>
					);
				})}
			</ul>
			{customized ? (
				<div className="flex px-2 pb-0.5">
					<Button variant="quiet" size="sm" onClick={resetWidgets}>
						{t("dashboard.widgets.reset")}
					</Button>
				</div>
			) : null}
		</div>
	);
}
