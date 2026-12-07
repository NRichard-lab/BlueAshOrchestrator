import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { ArrowRight, BookOpen } from "@/components/app-icons";
import { aoBridge } from "../../lib/bridge";
import { memoriesApi, type MemoryHit, type MemorySearchResult } from "../../lib/memories-api";
import { useUiStore } from "../../stores/ui-store";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { DashboardWidget, WidgetList, WidgetNote, WidgetRow } from "./DashboardWidget";

const RECENT_ROWS = 4;
const RESULT_ROWS = 6;

/** Everything this widget reads; invalidated as one when Settings may have changed the store. */
export const dashboardMemoriesQueryKey = ["dashboard", "memories"] as const;

/**
 * Meaning matches first, then word matches not already among them. Word
 * search always answers; meaning search (the optional local engine) only adds
 * to it when it is set up and running.
 */
export function mergeMemoryHits(results: MemorySearchResult): MemoryHit[] {
	const semantic = results.semantic ?? [];
	const seen = new Set(semantic.map((hit) => hit.attachmentId));
	return [...semantic, ...(results.keyword ?? []).filter((hit) => !seen.has(hit.attachmentId))];
}

/**
 * The user's Memories store, read only: search it and open what is found.
 * Choosing, creating or repairing the folder stays in Settings, so nothing
 * here can make or move a store.
 */
export function MemoriesWidget() {
	const { t, i18n } = useTranslation();
	const openGlobalSettings = useUiStore((state) => state.openGlobalSettings);
	const [query, setQuery] = useState("");
	const status = useQuery({ queryKey: [...dashboardMemoriesQueryKey, "status"], queryFn: memoriesApi.status, staleTime: 30_000 });
	const ready = status.data?.state === "ready";
	// Which store answered. Both the id and the folder: a store restored from a
	// backup into another folder keeps its id, and those are different files.
	const storeId = status.data?.storeId ?? "";
	const storeHome = status.data?.homePath ?? "";

	// Choosing, locating or repairing the folder happens in Settings, which is a
	// dialog over this page: the widget is never unmounted and would otherwise
	// still offer setup for a store that now exists. Re-read once it closes, and
	// show nothing of the old store until the new one has answered.
	const queryClient = useQueryClient();
	const [settling, setSettling] = useState(false);
	// Bumped on every transition. Reading the list is not scoped to a store, so
	// an answer can only be trusted under the status generation it was asked
	// in: a later generation never reads a key an earlier answer could occupy.
	const [generation, setGeneration] = useState(0);
	const settingsOpen = useUiStore((state) => state.settingsModal !== null);
	const settingsWasOpen = useRef(settingsOpen);
	useEffect(() => {
		const closed = settingsWasOpen.current && !settingsOpen;
		settingsWasOpen.current = settingsOpen;
		if (!closed) return;
		let active = true;
		setSettling(true);
		void (async () => {
			// Never refetch the key we were showing. `memoriesApi.list()` reads
			// whichever store the daemon has now, so refetching it under the old
			// store's key — which `invalidateQueries` would do, before React has
			// applied `settling` — writes the new store's rows into the old
			// store's entry, and a later visit back to it serves them.
			await queryClient.cancelQueries({ queryKey: dashboardMemoriesQueryKey });
			queryClient.removeQueries({ queryKey: [...dashboardMemoriesQueryKey, "recent"] });
			setGeneration((value) => value + 1);
			// The store this widget belongs to, before anything is read from it.
			await queryClient.refetchQueries({ queryKey: [...dashboardMemoriesQueryKey, "status"] });
			if (active) setSettling(false);
		})();
		return () => {
			active = false;
		};
	}, [queryClient, settingsOpen]);

	// Keyed by the store, so one store's rows are never served from the cache
	// while another is the one on screen: a different store is a different key
	// with no data yet, not stale rows that open files it does not have.
	const recent = useQuery({
		queryKey: [...dashboardMemoriesQueryKey, "recent", generation, storeId, storeHome],
		queryFn: () => memoriesApi.list(),
		enabled: ready && !settling,
		staleTime: 30_000,
		// Rows name files in one store; none of them outlive the key that holds
		// them, so going back to a store reads it again rather than remembering.
		gcTime: 0,
	});

	// Results belong to the store they were found in. A search started before
	// the folder changed can land after it, and its hits open files that are no
	// longer this store's, so every search carries the store it was asked of and
	// an answer for any other store is dropped.
	const search = useMutation({
		mutationFn: ({ words }: { words: string; storeId: string }) => memoriesApi.search(words),
	});
	const searchedStore = search.variables?.storeId;
	// While the store is settling, this store is not yet known: nothing already
	// on screen may be attributed to it.
	const stale = settling || (searchedStore !== undefined && searchedStore !== storeId);
	useEffect(() => {
		// Clear the previous store's results rather than render them against this one.
		if (stale) search.reset();
	}, [search, stale]);
	const updated = useMemo(() => new Intl.DateTimeFormat(i18n.resolvedLanguage, { dateStyle: "medium" }), [i18n.resolvedLanguage]);

	const submit = (event: FormEvent) => {
		event.preventDefault();
		const words = query.trim();
		if (!words) {
			search.reset();
			return;
		}
		search.mutate({ words, storeId });
	};
	const open = (attachmentId: string) => void aoBridge.app.openExternal(memoriesApi.contentUrl(attachmentId));

	const hits = search.data && !stale ? mergeMemoryHits(search.data) : undefined;
	// Rows are openable files. Show none until this store's own list has
	// arrived: not while the store is settling, and not while its list is still
	// being read or has failed.
	const listed = settling || recent.isPending || recent.isError ? undefined : recent.data;
	const newest = useMemo(
		() => [...(listed ?? [])].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)).slice(0, RECENT_ROWS),
		[listed],
	);

	return (
		<DashboardWidget
			icon={<BookOpen />}
			title={t("artifacts.title")}
			action={
				<Button variant="quiet" size="sm" onClick={() => openGlobalSettings("memories")}>
					{t("dashboard.manage")}
					<ArrowRight aria-hidden="true" />
				</Button>
			}
		>
			{status.isError ? (
				<WidgetNote role="alert">{t("dashboard.memories.unavailable")}</WidgetNote>
			) : !status.data ? (
				<WidgetNote role="status">{t("settings.memories.loading")}</WidgetNote>
			) : !ready ? (
				// Unconfigured, missing, locked or damaged: say which, and send the person to where it is fixed.
				<WidgetNote>{status.data.state === "unconfigured" ? t("dashboard.memories.setup") : status.data.reason || t("dashboard.memories.unavailable")}</WidgetNote>
			) : (
				<>
					<form className="flex items-center gap-2" role="search" onSubmit={submit}>
						<Input
							type="search"
							aria-label={t("settings.memories.searchLabel")}
							placeholder={t("settings.memories.searchPlaceholder")}
							value={query}
							onChange={(event) => setQuery(event.target.value)}
						/>
						<Button type="submit" variant="secondary" disabled={search.isPending || settling}>
							{t("settings.memories.search")}
						</Button>
					</form>
					{search.isError && !stale ? (
						<WidgetNote role="alert">{search.error instanceof Error ? search.error.message : t("dashboard.memories.unavailable")}</WidgetNote>
					) : hits && search.data ? (
						<>
							{hits.length === 0 ? (
								<WidgetNote role="status">{t("settings.memories.noResults")}</WidgetNote>
							) : (
								<WidgetList label={t("settings.memories.resultsLabel")}>
									{hits.slice(0, RESULT_ROWS).map((hit) => (
										<WidgetRow key={hit.attachmentId} onOpen={() => open(hit.attachmentId)}>
											<span className="flex min-w-0 flex-1 flex-col">
												<span className="truncate text-control text-foreground">{hit.title}</span>
												<span className="truncate text-xs text-muted-foreground">{hit.snippet || hit.relPath}</span>
											</span>
										</WidgetRow>
									))}
								</WidgetList>
							)}
							<WidgetNote>{search.data.semanticAvailable ? t("dashboard.memories.meaning") : t("dashboard.memories.wordsOnly")}</WidgetNote>
						</>
					) : settling || recent.isPending ? (
						// This store's own list has not arrived; the previous one's rows are not an answer for it.
						<WidgetNote role="status">{t("settings.memories.loading")}</WidgetNote>
					) : recent.isError ? (
						<WidgetNote role="alert">{t("dashboard.memories.unavailable")}</WidgetNote>
					) : newest.length === 0 ? (
						<WidgetNote>{t("settings.memories.empty")}</WidgetNote>
					) : (
						<WidgetList label={t("dashboard.memories.recent")}>
							{newest.map((memory) => {
								const first = memory.attachments[0];
								return (
									<WidgetRow key={memory.id} onOpen={first ? () => open(first.id) : undefined}>
										<span className="min-w-0 flex-1 truncate text-control text-foreground">{memory.title}</span>
										<span className="shrink-0 text-xs tabular-nums text-muted-foreground">{updated.format(new Date(memory.updatedAt))}</span>
									</WidgetRow>
								);
							})}
						</WidgetList>
					)}
				</>
			)}
		</DashboardWidget>
	);
}
