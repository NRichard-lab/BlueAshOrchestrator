import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { aoBridge } from "../../lib/bridge";
import { formatBytes, memoriesApi, type MemoriesImportReport, type MemoriesStatus, type Memory, type MemorySearchResult } from "../../lib/memories-api";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { SettingsRow } from "./SettingsRow";
import { SettingsSection } from "./SettingsSection";

/** The word a person types to confirm replacing an unreachable store with a new, empty one. */
const NEW_STORE_CONFIRMATION = "new";

const ENGINE_BUSY = new Set(["installing", "starting"]);

/**
 * Memories: where they are kept, whether that folder can be used, and what is in it.
 *
 * The folder is the user's. Nothing here creates one without being asked, and a folder that
 * cannot be reached is reported, never replaced by an empty one.
 */
export function MemoriesSection({ titleHidden = false }: { titleHidden?: boolean }) {
	const { t } = useTranslation();
	const [status, setStatus] = useState<MemoriesStatus | null>(null);
	const [error, setError] = useState<string | null>(null);
	const [notice, setNotice] = useState<string | null>(null);
	const [busy, setBusy] = useState(false);
	const [confirmNew, setConfirmNew] = useState("");
	const [confirmEmptyTrash, setConfirmEmptyTrash] = useState(false);
	const [importReport, setImportReport] = useState<MemoriesImportReport | null>(null);
	const [memories, setMemories] = useState<Memory[]>([]);
	const [trash, setTrash] = useState<Memory[]>([]);
	const [query, setQuery] = useState("");
	const [results, setResults] = useState<MemorySearchResult | null>(null);
	const mounted = useRef(true);

	const reload = useCallback(async () => {
		try {
			const next = await memoriesApi.status();
			if (!mounted.current) return;
			setStatus(next);
			if (next.state === "ready") {
				const [live, deleted] = await Promise.all([memoriesApi.list(), memoriesApi.list({ trash: true })]);
				if (!mounted.current) return;
				setMemories(live);
				setTrash(deleted);
			} else {
				setMemories([]);
				setTrash([]);
			}
		} catch (err) {
			if (mounted.current) setError(err instanceof Error ? err.message : String(err));
		}
	}, []);

	useEffect(() => {
		mounted.current = true;
		void reload();
		return () => {
			mounted.current = false;
		};
	}, [reload]);

	// Setup and start run in the background; follow them until they settle.
	const engineState = status?.engine.state;
	useEffect(() => {
		if (!engineState || !ENGINE_BUSY.has(engineState)) return;
		const timer = window.setInterval(() => void reload(), 3000);
		return () => window.clearInterval(timer);
	}, [engineState, reload]);

	const run = useCallback(
		async (action: () => Promise<unknown>, done?: string) => {
			setError(null);
			setNotice(null);
			setBusy(true);
			try {
				await action();
				if (done) setNotice(done);
			} catch (err) {
				setError(err instanceof Error ? err.message : String(err));
			} finally {
				setBusy(false);
				await reload();
			}
		},
		[reload],
	);

	const pickFolder = useCallback(
		(title: string) => aoBridge.app.chooseDirectory({ title, ...(status?.homePath || status?.defaultHome ? { defaultPath: status?.homePath || status?.defaultHome } : {}) }),
		[status?.defaultHome, status?.homePath],
	);

	const createAt = (folder: string) => run(() => memoriesApi.createStore(folder), t("settings.memories.created"));
	const chooseAndCreate = async () => {
		const folder = await pickFolder(t("settings.memories.chooseNewTitle"));
		if (folder) await createAt(folder);
	};
	const chooseAndLocate = async () => {
		const folder = await pickFolder(t("settings.memories.locateTitle"));
		if (folder) await run(() => memoriesApi.locateStore(folder), t("settings.memories.located"));
	};
	const chooseAndMove = async () => {
		const folder = await pickFolder(t("settings.memories.moveTitle"));
		if (folder) await run(() => memoriesApi.moveStore(folder), t("settings.memories.moved", { old: status?.homePath ?? "" }));
	};
	const exportAll = async () => {
		const folder = await aoBridge.app.chooseDirectory({ title: t("settings.memories.exportTitle") });
		if (!folder) return;
		const separator = folder.includes("\\") ? "\\" : "/";
		const destination = `${folder.replace(/[\\/]+$/, "")}${separator}Memories-${new Date().toISOString().replace(/[:.]/g, "-")}.zip`;
		await run(async () => {
			const result = await memoriesApi.exportAll(destination);
			setNotice(t("settings.memories.exported", { count: result.memories, files: result.files, destination: result.destination }));
		});
	};
	const runImport = () =>
		run(async () => {
			setImportReport(await memoriesApi.importArtifacts());
		});
	const search = async () => {
		if (!query.trim()) {
			setResults(null);
			return;
		}
		await run(async () => setResults(await memoriesApi.search(query.trim())));
	};

	if (!status) {
		return (
			<SettingsSection title={t("settings.memories")} titleHidden={titleHidden} grouped>
				{error ? <p role="alert" className="px-3 py-2 text-xs text-error">{error}</p> : <p className="px-3 py-2 text-xs text-muted-foreground">{t("settings.memories.loading")}</p>}
			</SettingsSection>
		);
	}

	const ready = status.state === "ready";
	const blocked = !ready && status.state !== "unconfigured";
	const writable = ready && !status.readOnly;

	return (
		<SettingsSection title={t("settings.memories")} titleHidden={titleHidden} grouped>
			<p className="px-3 pb-2 text-xs text-muted-foreground">{t("settings.memories.description")}</p>
			{error ? <p role="alert" className="px-3 pb-2 text-xs text-error">{error}</p> : null}
			{notice ? <p role="status" className="px-3 pb-2 text-xs text-muted-foreground">{notice}</p> : null}

			{status.state === "unconfigured" ? (
				<SettingsRow label={t("settings.memories.chooseLabel")} description={t("settings.memories.chooseDescription")}>
					<div className="flex w-full max-w-xl flex-col gap-2">
						<code className="select-text break-all text-xs text-settings-label" data-testid="memories-default-home">{status.defaultHome}</code>
						<div className="flex flex-wrap gap-2">
							<Button type="button" size="sm" disabled={busy} onClick={() => void createAt(status.defaultHome)}>{t("settings.memories.useDefault")}</Button>
							<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void chooseAndCreate()}>{t("settings.memories.chooseOther")}</Button>
							<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void chooseAndLocate()}>{t("settings.memories.locate")}</Button>
						</div>
					</div>
				</SettingsRow>
			) : (
				<SettingsRow
					label={t("settings.memories.folderLabel")}
					description={ready ? (status.readOnly ? t("settings.memories.readOnly") : t("settings.memories.folderDescription")) : status.reason}
				>
					<div className="flex w-full max-w-xl flex-col gap-2">
						<code className="select-text break-all text-xs text-settings-label" data-testid="memories-home">{status.homePath}</code>
						<div className="flex flex-wrap gap-2">
							{ready ? (
								<>
									<Button type="button" size="sm" variant="ghost" onClick={() => void run(() => aoBridge.app.openMemoriesPath(status.homePath))}>{t("settings.memories.openFolder")}</Button>
									<Button type="button" size="sm" variant="ghost" onClick={() => void run(() => navigator.clipboard.writeText(status.homePath), t("settings.memories.copied"))}>{t("settings.memories.copyPath")}</Button>
									<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void chooseAndMove()}>{t("settings.memories.move")}</Button>
								</>
							) : (
								<>
									<Button type="button" size="sm" disabled={busy} onClick={() => void run(() => memoriesApi.status())}>{t("settings.memories.retry")}</Button>
									<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void chooseAndLocate()}>{t("settings.memories.locate")}</Button>
								</>
							)}
						</div>
					</div>
				</SettingsRow>
			)}

			{blocked ? (
				<SettingsRow label={t("settings.memories.startOverLabel")} description={t("settings.memories.startOverDescription", { word: NEW_STORE_CONFIRMATION })}>
					<div className="flex w-full max-w-xl items-center gap-2">
						<Input aria-label={t("settings.memories.startOverConfirm", { word: NEW_STORE_CONFIRMATION })} placeholder={NEW_STORE_CONFIRMATION} value={confirmNew} onChange={(event) => setConfirmNew(event.target.value)} className="max-w-32" />
						<Button type="button" size="sm" variant="ghost" disabled={busy || confirmNew.trim().toLowerCase() !== NEW_STORE_CONFIRMATION} onClick={() => void chooseAndCreate().then(() => setConfirmNew(""))}>
							{t("settings.memories.startOver")}
						</Button>
					</div>
				</SettingsRow>
			) : null}

			{status.warnings.map((warning) => (
				<p key={warning} role="note" className="px-3 pb-2 text-xs text-muted-foreground">{warning}</p>
			))}

			{ready && status.stats ? (
				<SettingsRow
					label={t("settings.memories.contentsLabel")}
					description={t("settings.memories.contents", { memories: status.stats.memories, files: status.stats.attachments, versions: status.stats.versions, size: formatBytes(status.stats.bytes) })}
				>
					<div className="flex flex-wrap gap-2">
						<Button type="button" size="sm" variant="ghost" disabled={busy || status.stats.memories === 0} onClick={() => void exportAll()}>{t("settings.memories.export")}</Button>
					</div>
				</SettingsRow>
			) : null}

			{ready && status.legacyArtifactSessions > 0 ? (
				<SettingsRow label={t("settings.memories.importLabel")} description={t("settings.memories.importDescription", { count: status.legacyArtifactSessions })}>
					<div className="flex w-full max-w-xl flex-col gap-2">
						<div>
							<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void runImport()}>{t("settings.memories.import")}</Button>
						</div>
						{importReport ? (
							<p role="status" className="text-xs text-muted-foreground">
								{t("settings.memories.importResult", { status: importReport.status, files: importReport.filesImported, already: importReport.filesAlreadyImported, versions: importReport.versionsImported, links: importReport.shareLinksImported })}
								{(importReport.failures ?? []).length > 0 ? ` ${t("settings.memories.importFailures", { count: importReport.failures.length, report: importReport.reportPath })}` : ""}
							</p>
						) : null}
					</div>
				</SettingsRow>
			) : null}

			{ready ? (
				<SettingsRow label={t("settings.memories.engineLabel")} description={status.engine.error || t(`settings.memories.engine.${status.engine.state}`, { version: status.engine.version })}>
					<div className="flex flex-wrap gap-2">
						{status.engine.state === "not_installed" || (status.engine.state === "error" && !status.engine.initialized) ? (
							<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void run(() => memoriesApi.engine("setup"))}>{t("settings.memories.engineSetup")}</Button>
						) : null}
						{status.engine.state === "stopped" || (status.engine.state === "error" && status.engine.initialized) ? (
							<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void run(() => memoriesApi.engine("start"))}>{t("settings.memories.engineStart")}</Button>
						) : null}
						{status.engine.state === "running" ? (
							<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void run(() => memoriesApi.engine("stop"))}>{t("settings.memories.engineStop")}</Button>
						) : null}
						{status.engine.initialized && !ENGINE_BUSY.has(status.engine.state) ? (
							<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void run(() => memoriesApi.engine("rebuild"))}>{t("settings.memories.engineRebuild")}</Button>
						) : null}
					</div>
				</SettingsRow>
			) : null}

			{ready ? (
				<SettingsRow label={t("settings.memories.browseLabel")} description={t("settings.memories.browseDescription")}>
					<div className="flex w-full max-w-xl flex-col gap-2">
						<form
							className="flex items-center gap-2"
							onSubmit={(event) => {
								event.preventDefault();
								void search();
							}}
						>
							<Input aria-label={t("settings.memories.searchLabel")} placeholder={t("settings.memories.searchPlaceholder")} value={query} onChange={(event) => setQuery(event.target.value)} />
							<Button type="submit" size="sm" variant="ghost" disabled={busy}>{t("settings.memories.search")}</Button>
						</form>
						{results ? (
							<ul className="flex flex-col gap-1" aria-label={t("settings.memories.resultsLabel")}>
								{!results.semanticAvailable ? <li className="text-xs text-muted-foreground">{t("settings.memories.wordsOnly")}</li> : null}
								{[...results.semantic, ...results.keyword.filter((hit) => !results.semantic.some((s) => s.attachmentId === hit.attachmentId))].map((hit) => (
									<li key={hit.attachmentId} className="flex items-center justify-between gap-2 text-xs">
										<span className="min-w-0 truncate text-settings-label">{hit.title} / {hit.relPath}</span>
										<Button type="button" size="sm" variant="ghost" onClick={() => void aoBridge.app.openExternal(memoriesApi.contentUrl(hit.attachmentId))}>{t("settings.memories.open")}</Button>
									</li>
								))}
								{results.semantic.length + results.keyword.length === 0 ? <li className="text-xs text-muted-foreground">{t("settings.memories.noResults")}</li> : null}
							</ul>
						) : (
							<ul className="flex flex-col gap-1" aria-label={t("settings.memories.listLabel")}>
								{memories.slice(0, 50).map((memory) => (
									<li key={memory.id} className="flex items-center justify-between gap-2 text-xs">
										<span className="min-w-0 truncate text-settings-label">{memory.title} <span className="text-muted-foreground">{t("settings.memories.fileCount", { count: memory.attachments.length })}</span></span>
										<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void run(() => memoriesApi.remove(memory.id), t("settings.memories.movedToTrash", { title: memory.title }))}>{t("settings.memories.delete")}</Button>
									</li>
								))}
								{memories.length === 0 ? <li className="text-xs text-muted-foreground">{t("settings.memories.empty")}</li> : null}
							</ul>
						)}
					</div>
				</SettingsRow>
			) : null}

			{ready && trash.length > 0 ? (
				<SettingsRow label={t("settings.memories.trashLabel")} description={t("settings.memories.trashDescription", { count: trash.length })}>
					<div className="flex w-full max-w-xl flex-col gap-2">
						<ul className="flex flex-col gap-1" aria-label={t("settings.memories.trashLabel")}>
							{trash.slice(0, 20).map((memory) => (
								<li key={memory.id} className="flex items-center justify-between gap-2 text-xs">
									<span className="min-w-0 truncate text-settings-label">{memory.title}</span>
									<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void run(() => memoriesApi.restore(memory.id))}>{t("settings.memories.restore")}</Button>
								</li>
							))}
						</ul>
						<div className="flex items-center gap-2">
							{confirmEmptyTrash ? (
								<>
									<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => void run(() => memoriesApi.emptyTrash()).then(() => setConfirmEmptyTrash(false))}>{t("settings.memories.emptyTrashConfirm", { count: trash.length })}</Button>
									<Button type="button" size="sm" variant="ghost" onClick={() => setConfirmEmptyTrash(false)}>{t("settings.memories.cancel")}</Button>
								</>
							) : (
								<Button type="button" size="sm" variant="ghost" disabled={busy || !writable} onClick={() => setConfirmEmptyTrash(true)}>{t("settings.memories.emptyTrash")}</Button>
							)}
						</div>
					</div>
				</SettingsRow>
			) : null}
		</SettingsSection>
	);
}
