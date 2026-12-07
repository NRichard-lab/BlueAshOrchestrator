import { useState } from "react";
import { useTranslation } from "react-i18next";
import { GitPullRequest } from "@/components/app-icons";
import type { MessageKey } from "../../i18n/messages";
import type { DashboardPRState, DashboardPullRequest, DashboardReviews } from "../../lib/dashboard-overview";
import { cn } from "../../lib/utils";
import { Button } from "../ui/button";
import { DashboardWidget, WidgetFigure, WidgetList, WidgetNote, WidgetRow, WidgetStat, WidgetStats } from "./DashboardWidget";

const COLLAPSED_ROWS = 5;

// A cancelled run reads as the checks it left unfinished.
const stateLabel: Record<DashboardPRState, MessageKey> = {
	draft: "pr.blocker.draft",
	conflict: "pr.blocker.conflict",
	checks: "pr.blocker.checks",
	cancelled: "pr.blocker.checks",
	checking: "pr.blocker.checking",
	changes: "pr.blocker.changes",
	review: "pr.blocker.review",
	threads: "pr.blocker.threads",
	checks_unknown: "pr.card.checksUnknown",
	provider_blocked: "pr.merge.blocked",
	ready: "dashboard.reviews.ready",
};

function stateTone(state: DashboardPRState): string {
	if (state === "ready") return "text-success";
	if (state === "conflict" || state === "checks" || state === "cancelled") return "text-destructive";
	if (state === "changes" || state === "threads" || state === "provider_blocked") return "text-status-in-review";
	return "text-muted-foreground";
}

/** Open pull requests across every project, the ones waiting on a person first. */
export function ReviewsWidget({
	reviews,
	loading,
	unavailable,
	onOpen,
}: {
	reviews: DashboardReviews;
	loading: boolean;
	unavailable: boolean;
	onOpen: (pr: DashboardPullRequest) => void;
}) {
	const { t } = useTranslation();
	const [expanded, setExpanded] = useState(false);
	const shown = expanded ? reviews.pullRequests : reviews.pullRequests.slice(0, COLLAPSED_ROWS);

	return (
		<DashboardWidget icon={<GitPullRequest />} title={t("dashboard.reviews.title")}>
			{unavailable ? (
				<WidgetNote role="alert">{t("dashboard.reviews.unavailable")}</WidgetNote>
			) : loading ? (
				<WidgetNote role="status">{t("dashboard.loading")}</WidgetNote>
			) : (
				<>
					<WidgetFigure value={reviews.openCount} label={t("dashboard.reviews.open")} />
					<WidgetStats>
						<WidgetStat label={t("pr.blocker.changes")} value={reviews.changesCount} markClassName="bg-status-in-review" />
						<WidgetStat label={t("pr.blocker.review")} value={reviews.awaitingCount} markClassName="bg-muted-foreground" />
						<WidgetStat label={t("pr.blocker.checks")} value={reviews.failingCount} markClassName="bg-destructive" />
						<WidgetStat label={t("dashboard.reviews.ready")} value={reviews.readyCount} markClassName="bg-success" />
					</WidgetStats>
					{reviews.openCount === 0 ? (
						<WidgetNote>{t("dashboard.reviews.empty")}</WidgetNote>
					) : (
						<WidgetList label={t("dashboard.reviews.open")}>
							{shown.map((pr) => (
								<WidgetRow key={pr.key} onOpen={() => onOpen(pr)}>
									<span className="shrink-0 font-mono text-xs tabular-nums text-muted-foreground">#{pr.number}</span>
									<span className="min-w-0 flex-1 truncate text-control text-foreground">{pr.title}</span>
									<span className="hidden min-w-0 max-w-28 shrink-0 truncate text-xs text-muted-foreground @sm:inline">
										{pr.repository ?? pr.projectName}
									</span>
									<span className={cn("max-w-36 shrink-0 truncate text-xs", stateTone(pr.state))}>{t(stateLabel[pr.state])}</span>
								</WidgetRow>
							))}
						</WidgetList>
					)}
					{reviews.openCount > COLLAPSED_ROWS ? (
						<div className="flex justify-end">
							<Button variant="quiet" size="xs" aria-expanded={expanded} onClick={() => setExpanded((open) => !open)}>
								{expanded ? t("dashboard.showFewer") : t("dashboard.showAll", { total: reviews.openCount })}
							</Button>
						</div>
					) : null}
				</>
			)}
		</DashboardWidget>
	);
}
