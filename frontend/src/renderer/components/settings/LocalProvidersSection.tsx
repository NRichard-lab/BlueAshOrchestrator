import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getApiBaseUrl } from "../../lib/api-client";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { SettingsRow } from "./SettingsRow";
import { SettingsSection } from "./SettingsSection";
import { SettingsOptionMenu } from "./SettingsOptionMenu";

import type { components } from "../../../api/schema";
import {
	EndpointKeyEditor, EndpointModelDetails, LocalModelsSettings,
	type LocalModelsSettingsData, type LocalModelsSettingsPatch,
} from "./LocalModelsSettings";

type LocalEndpoint = components["schemas"]["LocalProvider"];
type LocalProvidersResponse = components["schemas"]["LocalProvidersListResponse"];

async function localRequest<T>(path: string, init?: RequestInit): Promise<T> {
	const response = await fetch(`${getApiBaseUrl()}/api/v1/${path}`, init);
	const body = await response.json().catch(() => null);
	if (!response.ok) throw new Error(body?.error || response.statusText);
	return body as T;
}

const KIND_OPTIONS = [
	{ value: "openai-compatible", label: "OpenAI-compatible" },
	{ value: "ollama", label: "Ollama" },
] as const;

/**
	* Desktop Local options: probe Ollama / llama.cpp, add LAN or Bionic-style
	* OpenAI-compatible servers, and link one endpoint+model to the Local worker.
	*/
export function LocalProvidersSection({ titleHidden = false }: { titleHidden?: boolean }) {
	const { t } = useTranslation();
	const [data, setData] = useState<LocalProvidersResponse | null>(null);
	const [settings, setSettings] = useState<LocalModelsSettingsData | null>(null);
	const [error, setError] = useState<string | null>(null);
	const [busy, setBusy] = useState(false);
	const [name, setName] = useState("bionic");
	const [baseUrl, setBaseUrl] = useState("http://127.0.0.1:1234");
	const [kind, setKind] = useState("openai-compatible");
	const [copied, setCopied] = useState<string | null>(null);
	const [linkEndpoint, setLinkEndpoint] = useState("");
	const [linkModel, setLinkModel] = useState("");
	const [linkApiKey, setLinkApiKey] = useState("");

	const reload = useCallback(async () => {
		setError(null);
		setBusy(true);
		try {
			const [providers, localSettings] = await Promise.allSettled([
				localRequest<LocalProvidersResponse>("local-providers"),
				localRequest<LocalModelsSettingsData>("local-models/settings"),
			]);
			if (localSettings.status === "fulfilled") setSettings(localSettings.value);
			if (providers.status === "rejected") throw providers.reason;
			const next = providers.value;
			setData(next);
			if (next.harnessLink?.linked) {
				setLinkEndpoint(next.harnessLink.endpointName || "");
				setLinkModel(next.harnessLink.model || "");
			}
			if (localSettings.status === "rejected") throw localSettings.reason;
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
		} finally {
			setBusy(false);
		}
	}, []);

	useEffect(() => {
		void reload();
	}, [reload]);

	const endpointOptions = useMemo(
		() => (data?.endpoints ?? []).map((endpoint) => ({ value: endpoint.name, label: endpoint.name })),
		[data?.endpoints],
	);

	const modelOptions = useMemo(() => {
		const endpoint = (data?.endpoints ?? []).find((item) => item.name === linkEndpoint);
		const models = endpoint?.models ?? [];
		const options = models.map((model) => ({ value: model, label: model }));
		if (linkModel && !models.includes(linkModel)) {
			options.unshift({ value: linkModel, label: linkModel });
		}
		return options;
	}, [data?.endpoints, linkEndpoint, linkModel]);

	const updateSettings = async (patch: LocalModelsSettingsPatch) => {
		setError(null);
		setBusy(true);
		try {
			const next = await localRequest<LocalModelsSettingsData>("local-models/settings", {
				method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(patch),
			});
			setSettings(next);
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
		} finally {
			setBusy(false);
		}
	};

	const updateKey = async (endpoint: string, key?: string) => {
		setError(null);
		setBusy(true);
		try {
			await localRequest(`local-providers/${encodeURIComponent(endpoint)}/key`, key
				? { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ apiKey: key }) }
				: { method: "DELETE" });
			await reload();
			return true;
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
			setBusy(false);
			return false;
		}
	};

	const addEndpoint = async () => {
		setError(null);
		setBusy(true);
		try {
			const response = await fetch(`${getApiBaseUrl()}/api/v1/local-providers`, {
				method: "POST",
				headers: { "Content-Type": "application/json" },
				body: JSON.stringify({ name, baseUrl, kind }),
			});
			const body = await response.json().catch(() => ({}));
			if (!response.ok) throw new Error((body as { error?: string }).error || response.statusText);
			await reload();
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
			setBusy(false);
		}
	};

	const removeEndpoint = async (endpointName: string) => {
		setError(null);
		setBusy(true);
		try {
			const response = await fetch(`${getApiBaseUrl()}/api/v1/local-providers/${encodeURIComponent(endpointName)}`, {
				method: "DELETE",
			});
			if (!response.ok && response.status !== 204) {
				const body = await response.json().catch(() => ({}));
				throw new Error((body as { error?: string }).error || response.statusText);
			}
			await reload();
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
			setBusy(false);
		}
	};

	const saveLink = async () => {
		setError(null);
		setBusy(true);
		try {
			const response = await fetch(`${getApiBaseUrl()}/api/v1/local-providers/harness-link`, {
				method: "PUT",
				headers: { "Content-Type": "application/json" },
				body: JSON.stringify({
					endpointName: linkEndpoint,
					model: linkModel,
					...(linkApiKey.trim() ? { apiKey: linkApiKey.trim() } : {}),
				}),
			});
			const body = await response.json().catch(() => ({}));
			if (!response.ok) throw new Error((body as { error?: string }).error || response.statusText);
			setLinkApiKey("");
			await reload();
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
			setBusy(false);
		}
	};

	const clearLink = async () => {
		setError(null);
		setBusy(true);
		try {
			const response = await fetch(`${getApiBaseUrl()}/api/v1/local-providers/harness-link`, { method: "DELETE" });
			if (!response.ok && response.status !== 204) {
				const body = await response.json().catch(() => ({}));
				throw new Error((body as { error?: string }).error || response.statusText);
			}
			setLinkEndpoint("");
			setLinkModel("");
			await reload();
		} catch (err) {
			setError(err instanceof Error ? err.message : String(err));
			setBusy(false);
		}
	};

	const applyPreset = (preset: { name: string; baseUrl: string; kind: string }) => {
		setName(preset.name);
		setBaseUrl(preset.baseUrl);
		setKind(preset.kind);
	};

	const copyConnection = async (endpoint: LocalEndpoint) => {
		const text = `${endpoint.harnessEnv}=${endpoint.baseUrl}`;
		await navigator.clipboard.writeText(text);
		setCopied(endpoint.name);
		window.setTimeout(() => setCopied((current) => (current === endpoint.name ? null : current)), 2000);
	};

	const useForLocal = (endpoint: LocalEndpoint) => {
		setLinkEndpoint(endpoint.name);
		const firstModel = endpoint.models?.[0] || "";
		setLinkModel(firstModel);
	};

	return (
		<SettingsSection title={t("settings.localProviders")} titleHidden={titleHidden} grouped>
			<p className="px-3 pb-2 text-xs text-muted-foreground">{t("settings.localProviders.description")}</p>
			{error ? <p role="alert" className="px-3 pb-2 text-xs text-error">{error}</p> : null}
			{data?.notes?.bionic ? <p className="px-3 pb-2 text-xs text-muted-foreground">{data.notes.bionic}</p> : null}
			{data?.notes?.lan ? <p className="px-3 pb-2 text-xs text-muted-foreground">{data.notes.lan}</p> : null}
			{data?.notes?.local ? <p className="px-3 pb-2 text-xs text-muted-foreground">{data.notes.local}</p> : null}

			{settings ? <LocalModelsSettings settings={settings} endpoints={data?.endpoints ?? []}
				busy={busy} onChange={(patch) => void updateSettings(patch)} /> : null}

			<SettingsRow
				label={t("settings.localProviders.linkTitle")}
				description={
					data?.harnessLink?.linked
						? t("settings.localProviders.linkActive", {
								endpoint: data.harnessLink.endpointName,
								model: data.harnessLink.model,
							})
						: t("settings.localProviders.linkIdle")
				}
			>
				<div className="flex w-full max-w-xl flex-col gap-2">
					{endpointOptions.length > 0 ? (
						<SettingsOptionMenu
							aria-label={t("settings.localProviders.linkEndpoint")}
							value={linkEndpoint}
							options={endpointOptions}
							onChange={(value) => {
								setLinkEndpoint(value);
								const endpoint = (data?.endpoints ?? []).find((item) => item.name === value);
								setLinkModel(endpoint?.models?.[0] ?? "");
							}}
						/>
					) : (
						<p className="text-xs text-muted-foreground">{t("settings.localProviders.linkNeedEndpoint")}</p>
					)}
					{modelOptions.length > 0 ? (
						<SettingsOptionMenu
							aria-label={t("settings.localProviders.linkModel")}
							value={linkModel}
							options={modelOptions}
							onChange={setLinkModel}
						/>
					) : (
						<Input
							aria-label={t("settings.localProviders.linkModel")}
							value={linkModel}
							onChange={(event) => setLinkModel(event.target.value)}
							placeholder={t("settings.localModels.modelPlaceholder")}
						/>
					)}
					<Input
						aria-label={t("settings.localProviders.linkApiKey")}
						type="password"
						autoComplete="off"
						value={linkApiKey}
						onChange={(event) => setLinkApiKey(event.target.value)}
						placeholder={
							data?.harnessLink?.hasApiKey
								? t("settings.localProviders.linkApiKeySet")
								: t("settings.localProviders.linkApiKeyOptional")
						}
					/>
					<div className="flex flex-wrap gap-1">
						<Button
							type="button"
							size="sm"
							disabled={busy || !linkEndpoint.trim() || !linkModel.trim()}
							onClick={() => void saveLink()}
						>
							{t("settings.localProviders.linkSave")}
						</Button>
						{data?.harnessLink?.linked ? (
							<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void clearLink()}>
								{t("settings.localProviders.linkClear")}
							</Button>
						) : null}
					</div>
					<p className="text-xs text-muted-foreground">{t("settings.localProviders.linkRequires")}</p>
				</div>
			</SettingsRow>

			{(data?.endpoints ?? []).map((endpoint) => (
				<SettingsRow
					key={endpoint.name}
					label={endpoint.name}
					description={
						<div className="flex flex-col gap-0.5">
							<span className="break-all font-mono text-xs">{endpoint.baseUrl}</span>
							<span className="text-xs text-muted-foreground">
								{endpoint.reachable
									? t("settings.localProviders.reachable", { count: endpoint.models?.length ?? 0 })
									: endpoint.error || t("settings.localProviders.unreachable")}
							</span>
							{endpoint.modelInfo?.length ? <EndpointModelDetails models={endpoint.modelInfo} /> : null}
						</div>
					}
				>
					<div className="flex flex-wrap items-center gap-1">
						<EndpointKeyEditor endpoint={endpoint} busy={busy} onChange={(key) => updateKey(endpoint.name, key)} />
						<Button type="button" size="sm" variant="ghost" onClick={() => useForLocal(endpoint)}>
							{t("settings.localProviders.useForLocal")}
						</Button>
						<Button type="button" size="sm" variant="ghost" onClick={() => void copyConnection(endpoint)}>
							{copied === endpoint.name ? t("settings.localProviders.copied") : t("settings.localProviders.copyEnv")}
						</Button>
						{!endpoint.builtin ? (
							<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void removeEndpoint(endpoint.name)}>
								{t("settings.localProviders.remove")}
							</Button>
						) : null}
					</div>
				</SettingsRow>
			))}

			<SettingsRow label={t("settings.localProviders.presets")}>
				<div className="flex flex-wrap gap-1">
					{(data?.presets ?? []).map((preset) => (
						<Button key={preset.name} type="button" size="sm" variant="ghost" onClick={() => applyPreset(preset)}>
							{preset.name}
						</Button>
					))}
					<Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void reload()}>
						{t("settings.localProviders.refresh")}
					</Button>
				</div>
			</SettingsRow>

			<SettingsRow label={t("settings.localProviders.add")}>
				<div className="flex w-full max-w-xl flex-col gap-2">
					<Input aria-label={t("settings.localProviders.name")} value={name} onChange={(event) => setName(event.target.value)} placeholder={t("settings.localModels.endpointPlaceholder")} />
					<Input aria-label={t("settings.localProviders.url")} value={baseUrl} onChange={(event) => setBaseUrl(event.target.value)} placeholder={t("settings.localModels.urlPlaceholder")} />
					<SettingsOptionMenu
						aria-label={t("settings.localProviders.kind")}
						value={kind}
						options={[...KIND_OPTIONS]}
						onChange={setKind}
					/>
					<Button type="button" size="sm" disabled={busy || !name.trim() || !baseUrl.trim()} onClick={() => void addEndpoint()}>
						{t("settings.localProviders.connect")}
					</Button>
				</div>
			</SettingsRow>
		</SettingsSection>
	);
}
