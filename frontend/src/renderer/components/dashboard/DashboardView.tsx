import { useNavigate } from "@tanstack/react-router";
import { ScrollArea } from "radix-ui";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { ArrowRight, LayoutDashboard, SlidersHorizontal, WandSparkles } from "@/components/app-icons";
import { useAutomations } from "../../hooks/useAutomations";
import { useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import type { DashboardAskSnapshot } from "../../lib/dashboard-ask";
import { dashboardOverview, dashboardReviews } from "../../lib/dashboard-overview";
import { boardKanbanColumnOrder } from "../../lib/session-presentation";
import { useDashboardWidgetsStore, type DashboardWidgetId } from "../../stores/dashboard-widgets-store";
import { STANDALONE_WORKSPACE_ID, type WorkspaceSummary } from "../../types/workspace";
import { PageTopbar, PageTopbarTitle } from "../PageTopbar";
import { Button } from "../ui/button";
import { AssistantChat, type AssistantChatHandle } from "./AssistantChat";
import { AutomationsWidget } from "./AutomationsWidget";
import { MemoriesWidget } from "./MemoriesWidget";
import { ReviewsWidget } from "./ReviewsWidget";
import { WidgetPreferences } from "./WidgetPreferences";
import { WorkersWidget } from "./WorkersWidget";

/** The clock the greeting and date read, refreshed often enough to cross noon and midnight on time. */
function useNow(): Date {
	const [now, setNow] = useState(() => new Date());
	useEffect(() => {
		const timer = window.setInterval(() => setNow(new Date()), 60_000);
		return () => window.clearInterval(timer);
	}, []);
	return now;
}

/** The calendar day as the person sees it; an ISO string would give the UTC day. */
function localDate(date: Date): string {
	const pad = (value: number) => String(value).padStart(2, "0");
	return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

function greetingKey(hour: number) {
	if (hour < 12) return "dashboard.brief.morning" as const;
	if (hour < 18) return "dashboard.brief.afternoon" as const;
	return "dashboard.brief.evening" as const;
}

export function DashboardView() {
	const { t, i18n } = useTranslation();
	const locale = i18n.resolvedLanguage;
	const navigate = useNavigate();
	const now = useNow();
	// Cloud projects included: a worker running there is as active as a local one.
	const workspaceQuery = useWorkspaceQuery({ includeCloud: true });
	const workspaces = workspaceQuery.data;
	// Absent data is never shown as zero: the widgets say which it is.
	const workspacesMissing = !workspaces;
	const workspacesUnavailable = workspacesMissing && Boolean(workspaceQuery.error);
	const automationsQuery = useAutomations();
	const automations = automationsQuery.data;
	const chatRef = useRef<AssistantChatHandle>(null);
	const [managingWidgets, setManagingWidgets] = useState(false);
	const widgetOrder = useDashboardWidgetsStore((state) => state.order);
	const hiddenWidgets = useDashboardWidgetsStore((state) => state.hidden);
	const visibleWidgets = useMemo(
		() => widgetOrder.filter((id) => !hiddenWidgets.includes(id)),
		[widgetOrder, hiddenWidgets],
	);

	// The same three routes the sidebar opens a worker through: a remote host's
	// session lives under its host, and the standalone workspace has no project
	// segment at all.
	const openSession = useCallback(
		({ hostId, projectId, sessionId }: { hostId?: string; projectId: string; sessionId: string }) => {
			if (hostId) {
				void navigate({
					to: "/host/$hostId/project/$projectId/session/$sessionId",
					params: { hostId, projectId, sessionId },
				});
				return;
			}
			if (projectId === STANDALONE_WORKSPACE_ID) {
				void navigate({ to: "/sessions/$sessionId", params: { sessionId } });
				return;
			}
			void navigate({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId, sessionId } });
		},
		[navigate],
	);

	const { overview, reviews } = useMemo(() => {
		const projectName = (workspace: WorkspaceSummary) =>
			workspace.id === STANDALONE_WORKSPACE_ID ? t("standalone.workspaceName") : workspace.name;
		const untitled = t("dashboard.untitledTask");
		return {
			overview: dashboardOverview(workspaces ?? [], boardKanbanColumnOrder, projectName, untitled),
			reviews: dashboardReviews(workspaces ?? [], projectName, untitled),
		};
	}, [workspaces, t]);

	const enabledAutomations = automations?.filter((automation) => automation.enabled).length ?? 0;

	// What a question about today carries: the counts on this page and nothing
	// else. A list that could not be read is left out rather than sent as zero:
	// the widgets say they are unknown, and the snapshot has to say the same.
	const snapshot = useMemo<DashboardAskSnapshot>(
		() => ({
			workers: workspaces
				? {
						active: overview.activeCount,
						projects: overview.projectCount,
						needsAttention: overview.attentionCount,
						stages: overview.stages.map((stage) => ({ column: stage.column, count: stage.workers.length })),
					}
				: undefined,
			pullRequests: workspaces
				? {
						open: reviews.openCount,
						changes: reviews.changesCount,
						awaiting: reviews.awaitingCount,
						failing: reviews.failingCount,
						ready: reviews.readyCount,
					}
				: undefined,
			automations: automations
				? {
						enabled: automations.filter((automation) => automation.enabled).length,
						paused: automations.filter((automation) => !automation.enabled).length,
						failed: automations.filter((automation) => automation.latestRun?.status === "failed").length,
					}
				: undefined,
		}),
		[workspaces, overview, reviews, automations],
	);

	// The brief and the suggested prompts write into the chat's composer and
	// focus it. Nothing is sent: the person reads the question, edits it if they
	// like, and presses send themselves.
	const ask = useCallback((question: string) => {
		chatRef.current?.fillAndFocus(question);
	}, []);

	const summary = useMemo(() => {
		const parts: string[] = [];
		if (workspaces) {
			if (overview.activeCount > 0) parts.push(t("dashboard.brief.workers", { count: overview.activeCount }));
			if (overview.attentionCount > 0) parts.push(t("dashboard.brief.attention", { count: overview.attentionCount }));
			if (reviews.openCount > 0) parts.push(t("dashboard.brief.pullRequests", { count: reviews.openCount }));
		}
		if (enabledAutomations > 0) parts.push(t("dashboard.brief.automations", { count: enabledAutomations }));
		// Only a dashboard that could read its work may call the day quiet.
		if (parts.length === 0) {
			if (workspaces) return t("dashboard.brief.quiet");
			return workspaceQuery.error ? t("dashboard.brief.unavailable") : t("dashboard.brief.loading");
		}
		return t("dashboard.brief.sentence", { summary: new Intl.ListFormat(locale, { style: "long", type: "conjunction" }).format(parts) });
	}, [workspaces, workspaceQuery.error, overview.activeCount, overview.attentionCount, reviews.openCount, enabledAutomations, locale, t]);

	const today = new Intl.DateTimeFormat(locale, { weekday: "short", month: "short", day: "numeric", year: "numeric" }).format(now);
	const weekday = new Intl.DateTimeFormat(locale, { weekday: "long" }).format(now);

	// One widget per id, so the saved order is the order they render in.
	const widget = (id: DashboardWidgetId) => {
		switch (id) {
			case "workers":
				return (
					<WorkersWidget
						key={id}
						overview={overview}
						loading={workspacesMissing && !workspacesUnavailable}
						unavailable={workspacesUnavailable}
						onOpen={openSession}
					/>
				);
			case "reviews":
				return (
					<ReviewsWidget
						key={id}
						reviews={reviews}
						loading={workspacesMissing && !workspacesUnavailable}
						unavailable={workspacesUnavailable}
						onOpen={openSession}
					/>
				);
			case "automations":
				return (
					<AutomationsWidget
						key={id}
						className="@3xl:col-span-2"
						automations={automations ?? []}
						loading={automationsQuery.isLoading}
						unavailable={!automations && Boolean(automationsQuery.error)}
						onManage={() => void navigate({ to: "/automations" })}
					/>
				);
			case "memories":
				return <MemoriesWidget key={id} />;
		}
	};

	return (
		<div className="flex min-h-0 flex-1 flex-col bg-background">
			<PageTopbar
				lead={
					<PageTopbarTitle as="h1" icon={<LayoutDashboard className="size-icon-md" aria-hidden="true" />}>
						{t("dashboard.title")}
					</PageTopbarTitle>
				}
				actions={
					<time dateTime={localDate(now)} className="px-2 text-xs tabular-nums whitespace-nowrap text-muted-foreground">
						{today}
					</time>
				}
			/>
			<ScrollArea.Root asChild type="hover" scrollHideDelay={500}>
				<main className="relative min-h-0 flex-1 overflow-hidden">
					<ScrollArea.Viewport className="h-full w-full overscroll-contain focus-visible:outline-none">
						{/* Sized by the center panel, which the sidebar and inspector narrow independently of the window. */}
						<div className="@container mx-auto w-full max-w-7xl px-4 pt-4 pb-6 @2xl:px-6 @2xl:pt-5">
							<div className="flex flex-col gap-6">
								<section aria-labelledby="dashboard-brief" className="flex flex-col items-start gap-3 rounded-xl bg-card p-5 @2xl:p-7">
									<p className="flex items-center gap-1.5 text-xs text-muted-foreground">
										<WandSparkles aria-hidden="true" className="size-icon-sm shrink-0" />
										<span>{weekday}</span>
										<span aria-hidden="true">·</span>
										<span>{t("dashboard.brief.label")}</span>
									</p>
									<h2 id="dashboard-brief" className="text-heading-lg font-semibold tracking-tight text-foreground">
										{t(greetingKey(now.getHours()))}
									</h2>
									<p className="max-w-prose text-sm text-muted-foreground">{summary}</p>
									<Button size="sm" onClick={() => ask(t("dashboard.ask.todayQuestion"))}>
										{t("dashboard.ask.today")}
										<ArrowRight aria-hidden="true" />
									</Button>
								</section>

								{/* One column when narrow; the chat moves beside the widgets once there is room for both. */}
								<div className="grid grid-cols-1 gap-x-4 gap-y-6 @5xl:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
									<section aria-labelledby="dashboard-widgets" className="flex min-w-0 flex-col gap-3">
										<div className="flex min-h-7 items-center gap-2">
											<h2 id="dashboard-widgets" className="min-w-0 flex-1 text-subtitle font-semibold text-foreground">
												{t("dashboard.widgets.title")}
											</h2>
											<Button
												variant="quiet"
												size="sm"
												aria-pressed={managingWidgets}
												aria-expanded={managingWidgets}
												onClick={() => setManagingWidgets((open) => !open)}
											>
												<SlidersHorizontal aria-hidden="true" />
												{t("dashboard.widgets.manage")}
											</Button>
										</div>
										{managingWidgets ? <WidgetPreferences /> : null}
										{visibleWidgets.length > 0 ? (
											<div className="grid grid-cols-1 items-start gap-4 @3xl:grid-cols-2">
												{visibleWidgets.map((id) => widget(id))}
											</div>
										) : (
											<p className="text-sm text-muted-foreground">{t("dashboard.widgets.allHidden")}</p>
										)}
									</section>
									<section aria-labelledby="dashboard-assistant" className="flex min-w-0 flex-col gap-3">
										<h2 id="dashboard-assistant" className="text-subtitle font-semibold text-foreground">
											{t("dashboard.assistant.title")}
										</h2>
										<AssistantChat ref={chatRef} snapshot={snapshot} />
									</section>
								</div>
							</div>
						</div>
					</ScrollArea.Viewport>
					<ScrollArea.Scrollbar orientation="vertical" className="z-10 flex w-2 touch-none select-none p-0.5">
						<ScrollArea.Thumb className="relative flex-1 rounded-full bg-[color-mix(in_srgb,var(--color-scrollbar)_42%,transparent)] hover:bg-[color-mix(in_srgb,var(--color-scrollbar)_56%,transparent)]" />
					</ScrollArea.Scrollbar>
				</main>
			</ScrollArea.Root>
		</div>
	);
}
