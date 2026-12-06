import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { ArrowRight, Zap } from "@/components/app-icons";
import type { Automation } from "../../hooks/useAutomations";
import { useScheduleLabel } from "../AutomationsView";
import { Badge } from "../ui/badge";
import { Button } from "../ui/button";
import { DashboardWidget, WidgetList, WidgetNote, WidgetRow } from "./DashboardWidget";

const COLLAPSED_ROWS = 4;

function time(value: string | null | undefined): number {
	return value ? Date.parse(value) || Number.POSITIVE_INFINITY : Number.POSITIVE_INFINITY;
}

/** Enabled ones by their next run, soonest first; paused ones after them. */
export function orderAutomations(automations: readonly Automation[]): Automation[] {
	return [...automations].sort(
		(a, b) =>
			Number(b.enabled) - Number(a.enabled) ||
			time(a.nextRunAt) - time(b.nextRunAt) ||
			a.displayName.localeCompare(b.displayName),
	);
}

/** The scheduled automations the daemon holds: what runs, when, and how the last run went. */
export function AutomationsWidget({
	automations,
	loading,
	unavailable,
	onManage,
	className,
}: {
	automations: readonly Automation[];
	loading: boolean;
	unavailable: boolean;
	onManage: () => void;
	className?: string;
}) {
	const { t, i18n } = useTranslation();
	const scheduleLabel = useScheduleLabel();
	const [expanded, setExpanded] = useState(false);
	const ordered = useMemo(() => orderAutomations(automations), [automations]);
	const shown = expanded ? ordered : ordered.slice(0, COLLAPSED_ROWS);
	const nextRun = useMemo(
		() => new Intl.DateTimeFormat(i18n.resolvedLanguage, { dateStyle: "medium", timeStyle: "short" }),
		[i18n.resolvedLanguage],
	);

	return (
		<DashboardWidget
			className={className}
			icon={<Zap />}
			title={t("automations.title")}
			action={
				<Button variant="quiet" size="sm" onClick={onManage}>
					{t("dashboard.manage")}
					<ArrowRight aria-hidden="true" />
				</Button>
			}
		>
			{unavailable ? (
				<WidgetNote role="alert">{t("dashboard.automations.unavailable")}</WidgetNote>
			) : loading ? (
				<WidgetNote role="status">{t("dashboard.loading")}</WidgetNote>
			) : ordered.length === 0 ? (
				<WidgetNote>{t("automations.empty.title")}</WidgetNote>
			) : (
				<WidgetList label={t("automations.title")}>
					{shown.map((automation) => {
						const run = automation.latestRun?.status;
						const due = Date.parse(automation.nextRunAt);
						return (
							<WidgetRow key={automation.id}>
								<span className="flex min-w-0 flex-1 flex-col">
									<span className="truncate text-control text-foreground">{automation.displayName}</span>
									<span className="truncate text-xs text-muted-foreground">{scheduleLabel(automation.rrule)}</span>
								</span>
								{!automation.enabled ? (
									<Badge>{t("automations.paused")}</Badge>
								) : run === "failed" ? (
									<Badge variant="error">{t("automations.runStatus.failed")}</Badge>
								) : run === "pending" || run === "spawning" || run === "running" ? (
									<Badge>{t(`automations.runStatus.${run}`)}</Badge>
								) : Number.isNaN(due) ? null : (
									<span className="hidden shrink-0 text-xs tabular-nums text-muted-foreground @sm:inline">
										{t("automations.nextRunAt", { time: nextRun.format(due) })}
									</span>
								)}
							</WidgetRow>
						);
					})}
				</WidgetList>
			)}
			{ordered.length > COLLAPSED_ROWS ? (
				<div className="flex justify-end">
					<Button variant="quiet" size="xs" aria-expanded={expanded} onClick={() => setExpanded((open) => !open)}>
						{expanded ? t("dashboard.showFewer") : t("dashboard.showAll", { total: ordered.length })}
					</Button>
				</div>
			) : null}
		</DashboardWidget>
	);
}
