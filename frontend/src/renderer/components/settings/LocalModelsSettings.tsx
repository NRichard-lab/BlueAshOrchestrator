import { useState } from "react";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { SettingsOptionMenu } from "./SettingsOptionMenu";
import { SettingsRow } from "./SettingsRow";

export type LocalModelsSettingsData = components["schemas"]["LocalModelsSettingsResponse"];
export type LocalModelsSettingsPatch = components["schemas"]["PutLocalModelsSettingsRequest"];
type Endpoint = components["schemas"]["LocalProvider"];
type Model = components["schemas"]["LocalModelCapabilities"];

export function LocalModelsSettings({ settings, endpoints, busy, onChange }: {
	settings: LocalModelsSettingsData;
	endpoints: Endpoint[];
	busy: boolean;
	onChange: (patch: LocalModelsSettingsPatch) => void;
}) {
	const { t } = useTranslation();
	const models = endpoints.flatMap((endpoint) => endpoint.models?.map((model) => `${endpoint.name}/${model}`) ?? []);
	if (settings.default && !models.includes(settings.default)) models.unshift(settings.default);
	const instructionOptions = (["standard", "compact", "none"] as const).map((value) => ({
		value, label: t(`settings.localModels.instructions.${value}`),
	}));
	return <>
		<SettingsRow label={t("settings.localModels.title")} description={settings.readiness.state === "configured"
			? t(settings.readiness.verifiedModels?.length ? "settings.localModels.hasVerified" : "settings.localModels.unverified")
			: settings.readiness.reason || t("settings.localModels.needsSetup")} />
		<SettingsRow label={t("settings.localModels.defaultModel")}>
			<SettingsOptionMenu aria-label={t("settings.localModels.defaultModel")} value={settings.default ?? ""}
				options={[{ value: "", label: t("settings.localModels.noDefault") }, ...models.map((id) => ({ value: id, label: id }))]}
				disabled={busy} searchable onChange={(value) => onChange({ default: value })} />
		</SettingsRow>
		<SettingsRow label={t("settings.localModels.instructions")}>
			<SettingsOptionMenu aria-label={t("settings.localModels.instructions")} value={settings.instructions}
				options={instructionOptions} disabled={busy} onChange={(instructions) => onChange({ instructions })} />
		</SettingsRow>
	</>;
}

export function EndpointModelDetails({ models }: { models: Model[] }) {
	const { t, i18n } = useTranslation();
	const labels = new Intl.NumberFormat(i18n.language);
	const sources: Record<string, string> = {
		assumed: t("settings.localModels.source.assumed"), detected: t("settings.localModels.source.detected"),
		observed: t("settings.localModels.source.observed"), override: t("settings.localModels.source.override"),
	};
	return <ul className="flex flex-col gap-2">
		{models.map((model) => (
			<li key={model.id} className="flex flex-col gap-0.5">
				<span className="break-all text-xs text-foreground">
					{model.model} · {t(model.verified ? "settings.localModels.verified" : "settings.localModels.unverified")}
				</span>
				<span className="flex flex-wrap gap-x-2 text-xs text-muted-foreground">
					<span>{t(model.tools.value ? "settings.localModels.tools" : "settings.localModels.chatOnly")} ({sources[model.tools.source] ?? model.tools.source})</span>
					<span>{t("settings.localModels.context", { count: labels.format(model.context.value) })} ({sources[model.context.source] ?? model.context.source})</span>
					<span>{t(model.thinking.value ? "settings.localModels.thinking" : "settings.localModels.noThinking")} ({sources[model.thinking.source] ?? model.thinking.source})</span>
					<span>{t(model.vision.value ? "settings.localModels.vision" : "settings.localModels.noVision")} ({sources[model.vision.source] ?? model.vision.source})</span>
				</span>
			</li>
		))}
	</ul>;
}

export function EndpointKeyEditor({ endpoint, busy, onChange }: {
	endpoint: Endpoint;
	busy: boolean;
	onChange: (key?: string) => Promise<boolean>;
}) {
	const { t } = useTranslation();
	const [key, setKey] = useState("");
	const label = t("settings.localModels.endpointKey", { endpoint: endpoint.name });
	async function update(value?: string) {
		if (await onChange(value)) setKey("");
	}
	return <div className="flex flex-wrap items-center gap-1">
		<Input className="w-44" type="password" aria-label={label} autoComplete="off" value={key}
			placeholder={t(endpoint.hasApiKey ? "settings.localModels.keyStored" : "settings.localModels.keyOptional")}
			onChange={(event) => setKey(event.target.value)} />
		<Button type="button" size="sm" disabled={busy || !key.trim()} onClick={() => void update(key.trim())}>
			{t("settings.localModels.saveKey")}
		</Button>
		{endpoint.hasApiKey ? <Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void update()}>
			{t("settings.localModels.clearKey")}
		</Button> : null}
	</div>;
}
