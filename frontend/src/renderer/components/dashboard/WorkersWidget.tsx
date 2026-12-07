import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { TriangleAlert, Users } from "@/components/app-icons";
import type { DashboardOverview, DashboardWorker } from "../../lib/dashboard-overview";
import { getKanbanColumnView, getSessionStatusView } from "../../lib/session-presentation";
import { Button } from "../ui/button";
import { DashboardWidget, WidgetFigure, WidgetList, WidgetNote, WidgetRow, WidgetStat, WidgetStats } from "./DashboardWidget";

/** Rows shown before "Show all": enough to see who needs a person without the widget taking the page. */
const COLLAPSED_ROWS = 5;

/** Every project's active workers: how many, where they stand, and who needs a person first. */
export function WorkersWidget({
	overview,
	loading,
	unavailable,
	onOpen,
}: {
	overview: DashboardOverview;
	/** The workspace list has not arrived yet; the counts below are not its answer. */
	loading: boolean;
	/** The workspace list could not be read; the counts below would be a guess. */
	unavailable: boolean;
	onOpen: (worker: DashboardWorker) => void;
}) {
	const { t } = useTranslation();
	const [expanded, setExpanded] = useState(false);
	// Workers a person has to act on lead; within each group the newest activity stays first.
	const ordered = useMemo(
		() => [...overview.workers].sort((a, b) => Number(b.needsAttention) - Number(a.needsAttention)),
		[overview.workers],
	);
	const shown = expanded ? ordered : ordered.slice(0, COLLAPSED_ROWS);

	return (
		<DashboardWidget icon={<Users />} title={t("dashboard.workers.title")}>
			{unavailable ? (
				<WidgetNote role="alert">{t("dashboard.workers.unavailable")}</WidgetNote>
			) : loading ? (
				<WidgetNote role="status">{t("dashboard.loading")}</WidgetNote>
			) : (
				<>
					<div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
						<WidgetFigure value={overview.activeCount} label={t("dashboard.activeWorkers")} />
						{overview.attentionCount > 0 ? (
							<p className="flex items-center gap-1.5 text-xs text-warning">
								<TriangleAlert aria-hidden="true" className="size-icon-sm shrink-0" />
								<span className="tabular-nums">{overview.attentionCount}</span>
								<span>{t("dashboard.needsAttention")}</span>
							</p>
						) : null}
					</div>
					<WidgetStats>
						{overview.stages.map((stage) => {
							const view = getKanbanColumnView(stage.column, t);
							return <WidgetStat key={stage.column} label={view.label} value={stage.workers.length} markClassName={view.dotClassName} />;
						})}
					</WidgetStats>
					{ordered.length === 0 ? (
						<WidgetNote>{t("dashboard.empty.body")}</WidgetNote>
					) : (
						<WidgetList label={t("dashboard.activeWorkers")}>
							{shown.map((worker) => (
								<WorkerRow key={`${worker.hostId ?? ""}:${worker.projectId}:${worker.sessionId}`} worker={worker} onOpen={() => onOpen(worker)} />
							))}
						</WidgetList>
					)}
					<div className="flex flex-wrap items-center justify-between gap-2">
						<p className="flex gap-3 text-xs text-muted-foreground">
							<span>
								{t("dashboard.projects")} <span className="tabular-nums text-foreground">{overview.projectCount}</span>
							</span>
							<span>
								{t("dashboard.completed")} <span className="tabular-nums text-foreground">{overview.completedCount}</span>
							</span>
						</p>
						{ordered.length > COLLAPSED_ROWS ? (
							<Button variant="quiet" size="xs" aria-expanded={expanded} onClick={() => setExpanded((open) => !open)}>
								{expanded ? t("dashboard.showFewer") : t("dashboard.showAll", { total: ordered.length })}
							</Button>
						) : null}
					</div>
				</>
			)}
		</DashboardWidget>
	);
}

function WorkerRow({ worker, onOpen }: { worker: DashboardWorker; onOpen: () => void }) {
	const { t } = useTranslation();
	// The daemon's phrase when it sent one; the status label is the fallback a
	// daemon too old to derive a phase leaves us with.
	const phase = worker.phase ?? getSessionStatusView(worker.status, t).label;
	return (
		<WidgetRow onOpen={onOpen}>
			{worker.needsAttention ? (
				<TriangleAlert aria-label={t("dashboard.needsAttention")} className="size-icon-sm shrink-0 text-warning" />
			) : null}
			<span className="min-w-0 flex-1 truncate text-control text-foreground">{worker.title}</span>
			<span className="hidden min-w-0 max-w-32 shrink-0 truncate text-xs text-muted-foreground @sm:inline">{worker.projectName}</span>
			<span className="max-w-32 shrink-0 truncate text-xs text-muted-foreground">{phase}</span>
		</WidgetRow>
	);
}
