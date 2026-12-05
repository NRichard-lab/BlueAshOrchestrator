import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Archive, Search } from "@/components/app-icons";
import { memoriesApi, type MemoriesStatus } from "../lib/memories-api";
import { useUiStore } from "../stores/ui-store";
import { Button } from "./ui/button";
import { CloseButton } from "./ui/close-button";

const SEARCH_NOTICE_KEY = "ao.memories.searchNoticeDismissed";

function searchNoticeDismissed(): boolean {
	try {
		return window.localStorage.getItem(SEARCH_NOTICE_KEY) === "1";
	} catch {
		return false;
	}
}

export const memoriesStatusQueryKey = ["memories", "status"] as const;

/**
 * What the Memories page says before the list when Memories needs the user.
 *
 * A folder that is not chosen or cannot be reached blocks everything, so it
 * always shows. Search by meaning is an optional download of about 2 GB that
 * nothing else asks about, so it is offered here once and can be dismissed.
 */
export function MemoriesSetupNotice() {
	const { t } = useTranslation();
	const openSettings = useUiStore((state) => state.openGlobalSettings);
	const [dismissed, setDismissed] = useState(searchNoticeDismissed);
	const { data: status } = useQuery<MemoriesStatus>({ queryKey: memoriesStatusQueryKey, queryFn: () => memoriesApi.status(), retry: false, staleTime: 30_000 });
	if (!status) return null;

	if (status.state !== "ready") {
		return (
			<div role="alert" className="mx-4 mt-3 flex shrink-0 items-center gap-2.5 rounded-lg border border-border bg-surface px-4 py-2.5">
				<Archive aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
				<p className="min-w-0 flex-1 text-sm text-foreground">{t(`memories.notice.store.${status.state}`, { path: status.homePath })}</p>
				<Button type="button" size="sm" variant="secondary" className="shrink-0" onClick={() => openSettings("memories")}>{t("memories.notice.openSettings")}</Button>
			</div>
		);
	}

	if (status.engine.state !== "not_installed" || dismissed) return null;
	return (
		<div role="status" className="mx-4 mt-3 flex shrink-0 items-center gap-2.5 rounded-lg border border-border bg-surface px-4 py-2.5">
			<Search aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
			<p className="min-w-0 flex-1 text-sm text-foreground">{t("memories.notice.search")}</p>
			<Button type="button" size="sm" variant="secondary" className="shrink-0" onClick={() => openSettings("memories")}>{t("memories.notice.searchSetup")}</Button>
			<CloseButton
				size="icon-sm"
				aria-label={t("memories.notice.dismiss")}
				onClick={() => {
					setDismissed(true);
					try {
						window.localStorage.setItem(SEARCH_NOTICE_KEY, "1");
					} catch {
						// Best-effort: it stays dismissed for this window.
					}
				}}
			/>
		</div>
	);
}
