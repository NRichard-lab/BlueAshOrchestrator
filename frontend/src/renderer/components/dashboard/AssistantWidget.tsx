import { useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { ArrowRight, WandSparkles } from "@/components/app-icons";
import type { MessageKey } from "../../i18n/messages";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { DashboardWidget, WidgetNote } from "./DashboardWidget";

const SUGGESTIONS: MessageKey[] = [
	"dashboard.assistant.suggest.attention",
	"dashboard.assistant.suggest.plan",
	"dashboard.assistant.suggest.reviews",
];

/**
 * The way into a chat about the day. It holds no conversation of its own: a
 * question opens the app's new chat with the dashboard's counts above it, and
 * the agent, its permissions and the send all stay there.
 */
export function AssistantWidget({ onAsk, failed }: { onAsk: (question: string) => void; failed: boolean }) {
	const { t } = useTranslation();
	const [question, setQuestion] = useState("");

	const submit = (event: FormEvent) => {
		event.preventDefault();
		const asked = question.trim();
		if (asked) onAsk(asked);
	};

	return (
		<DashboardWidget icon={<WandSparkles />} title={t("dashboard.ask.today")}>
			<WidgetNote>{t("dashboard.assistant.privacy")}</WidgetNote>
			<ul aria-label={t("dashboard.assistant.suggestions")} className="flex flex-wrap gap-1.5">
				{SUGGESTIONS.map((key) => (
					<li key={key}>
						<Button variant="outline" size="sm" shape="pill" onClick={() => onAsk(t(key))}>
							{t(key)}
							<ArrowRight aria-hidden="true" />
						</Button>
					</li>
				))}
			</ul>
			<form className="flex flex-wrap items-center gap-2" onSubmit={submit}>
				<Input
					className="min-w-40 flex-1"
					aria-label={t("dashboard.assistant.inputLabel")}
					placeholder={t("dashboard.assistant.inputLabel")}
					value={question}
					onChange={(event) => setQuestion(event.target.value)}
				/>
				<Button type="submit" variant="secondary" disabled={!question.trim()}>
					{t("dashboard.assistant.send")}
				</Button>
			</form>
			{failed ? <WidgetNote role="alert">{t("dashboard.ask.failed")}</WidgetNote> : null}
		</DashboardWidget>
	);
}
