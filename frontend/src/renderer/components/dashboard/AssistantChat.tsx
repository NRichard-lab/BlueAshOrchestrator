import { useQuery } from "@tanstack/react-query";
import { forwardRef, useCallback, useEffect, useImperativeHandle, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { ArrowRight, LoaderCircle, Send, WandSparkles } from "@/components/app-icons";
import type { MessageKey } from "../../i18n/messages";
import { dashboardChatSystemPrompt, type DashboardAskSnapshot } from "../../lib/dashboard-ask";
import {
	fetchLocalChatAvailability,
	isLocalChatFailure,
	sendLocalChat,
	type LocalChatFailure,
	type LocalChatTurn,
} from "../../lib/dashboard-chat";
import { useUiStore } from "../../stores/ui-store";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { DashboardWidget, WidgetNote } from "./DashboardWidget";

const SUGGESTIONS: MessageKey[] = [
	"dashboard.assistant.suggest.attention",
	"dashboard.assistant.suggest.plan",
	"dashboard.assistant.suggest.reviews",
];

export const localChatAvailabilityQueryKey = ["dashboard", "local-chat-availability"] as const;

/** One exchange the person can read back. The system context is never shown. */
interface Turn {
	role: "user" | "assistant";
	text: string;
}

/** What the brief and the suggested prompts drive: this chat's own composer. */
export interface AssistantChatHandle {
	/**
	 * Puts a question in the composer and focuses it. Nothing is sent: the
	 * person reads it, edits it if they like, and presses send themselves.
	 */
	fillAndFocus: (question: string) => void;
}

/**
 * The dashboard's chat about today. It answers from the counts on this page,
 * through the endpoint and model linked to Local in Settings → Harness → Local
 * — the only model this surface will use. There is no agent picker, no account
 * and no hosted fallback: when nothing is linked it says what to link instead
 * of asking somewhere else.
 *
 * The day's counts ride along as a system message on every turn, rebuilt from
 * the snapshot as it changes, so a follow-up is answered against the same day
 * as the question that opened the conversation.
 */
export const AssistantChat = forwardRef<AssistantChatHandle, { snapshot: DashboardAskSnapshot }>(
	function AssistantChat({ snapshot }, ref) {
		const { t } = useTranslation();
		const openGlobalSettings = useUiStore((state) => state.openGlobalSettings);
		const [question, setQuestion] = useState("");
		const [turns, setTurns] = useState<Turn[]>([]);
		const [pending, setPending] = useState(false);
		const [failure, setFailure] = useState<LocalChatFailure | null>(null);
		const inputRef = useRef<HTMLInputElement>(null);
		const transcriptEndRef = useRef<HTMLDivElement>(null);

		const availability = useQuery({
			queryKey: localChatAvailabilityQueryKey,
			queryFn: fetchLocalChatAvailability,
			staleTime: 30_000,
			retry: false,
		});
		// Only a link that was actually read counts as ready: a link that could not
		// be read must not look like a model standing by.
		const linked = availability.data?.linked === true;

		useImperativeHandle(
			ref,
			() => ({
				fillAndFocus: (asked: string) => {
					setQuestion(asked);
					inputRef.current?.focus();
				},
			}),
			[],
		);

		// Keep the newest turn in view as the conversation grows, without moving
		// anything while the person is reading an older one.
		useEffect(() => {
			if (turns.length === 0 && !pending) return;
			transcriptEndRef.current?.scrollIntoView({ block: "nearest" });
		}, [turns, pending]);

		/**
		 * Asks one question on top of `base`. A retry passes the conversation as it
		 * stood before the question that failed, so asking again replaces that turn
		 * rather than sending it twice.
		 */
		const ask = useCallback(
			async (asked: string, base: Turn[]) => {
				const history: LocalChatTurn[] = [
					{ role: "system", content: dashboardChatSystemPrompt(snapshot) },
					...base.map((turn) => ({ role: turn.role, content: turn.text }) satisfies LocalChatTurn),
					{ role: "user", content: asked },
				];
				setTurns([...base, { role: "user", text: asked }]);
				setQuestion("");
				setFailure(null);
				setPending(true);
				try {
					const reply = await sendLocalChat(history);
					setTurns([...base, { role: "user", text: asked }, { role: "assistant", text: reply.reply }]);
				} catch (error) {
					setFailure(
						isLocalChatFailure(error)
							? error
							: { reason: "failed", detail: error instanceof Error ? error.message : String(error) },
					);
					// The link may have gone away mid-conversation; re-read it so the
					// surface can say which prerequisite is missing now.
					void availability.refetch();
				} finally {
					setPending(false);
				}
			},
			[availability, snapshot],
		);

		const submit = (event: FormEvent) => {
			event.preventDefault();
			const asked = question.trim();
			if (asked && !pending) void ask(asked, turns);
		};

		/** The last question again, after a failure, without retyping it. */
		const retry = () => {
			if (pending) return;
			const index = turns.map((turn) => turn.role).lastIndexOf("user");
			if (index === -1) return;
			void ask(turns[index].text, turns.slice(0, index));
		};

		const modelLabel = availability.data?.model
			? t("dashboard.assistant.answeredBy", {
					endpoint: availability.data.endpointName ?? "",
					model: availability.data.model,
				})
			: null;

		return (
			<DashboardWidget
				icon={<WandSparkles />}
				title={t("dashboard.ask.today")}
				action={
					linked && modelLabel ? (
						<span className="shrink-0 truncate text-xs text-muted-foreground" title={modelLabel}>
							{modelLabel}
						</span>
					) : null
				}
			>
				{availability.isLoading ? <WidgetNote>{t("dashboard.assistant.checking")}</WidgetNote> : null}

				{/* The conversation stays readable whatever the link does. A link that
				    goes away mid-chat costs the next turn, never the turns already
				    answered. */}
				{turns.length > 0 || pending ? (
					<div className="max-h-80 min-h-0 overflow-y-auto overscroll-contain">
						<ol aria-label={t("dashboard.assistant.transcript")} className="flex flex-col gap-3">
							{turns.map((turn, index) => (
								// Turns are only ever appended, and a retry drops the tail, so the
								// index is stable for the turn it labels.
								<li key={`${turn.role}-${index}`} className="flex flex-col gap-1">
									<span className="text-caption text-muted-foreground">
										{turn.role === "user" ? t("dashboard.assistant.you") : t("dashboard.assistant.reply")}
									</span>
									<p className="text-sm whitespace-pre-wrap break-words text-foreground">{turn.text}</p>
								</li>
							))}
						</ol>
						<p aria-live="polite" className="flex min-h-5 items-center gap-1.5 text-xs text-muted-foreground">
							{pending ? (
								<>
									<LoaderCircle aria-hidden="true" className="size-icon-sm shrink-0 animate-spin motion-reduce:animate-none" />
									<span>{t("dashboard.assistant.thinking")}</span>
								</>
							) : null}
						</p>
						<div ref={transcriptEndRef} />
					</div>
				) : linked ? (
					<WidgetNote>{t("dashboard.assistant.privacy")}</WidgetNote>
				) : null}

				{!availability.isLoading && !linked ? (
					<>
						<WidgetNote role="alert">
							{availability.error ? t("dashboard.assistant.linkUnreadable") : t("dashboard.assistant.notLinked")}
						</WidgetNote>
						<div className="flex flex-wrap gap-2">
							<Button variant="secondary" size="sm" onClick={() => openGlobalSettings("localProviders")}>
								{t("dashboard.assistant.openLocalSettings")}
								<ArrowRight aria-hidden="true" />
							</Button>
							<Button variant="quiet" size="sm" onClick={() => void availability.refetch()}>
								{t("dashboard.assistant.recheck")}
							</Button>
						</div>
					</>
				) : null}

				{linked ? (
					<>
						{turns.length === 0 ? (
							<ul aria-label={t("dashboard.assistant.suggestions")} className="flex flex-wrap gap-1.5">
								{SUGGESTIONS.map((key) => (
									<li key={key}>
										<Button
											variant="outline"
											size="sm"
											shape="pill"
											onClick={() => {
												setQuestion(t(key));
												inputRef.current?.focus();
											}}
										>
											{t(key)}
										</Button>
									</li>
								))}
							</ul>
						) : null}

						<form className="flex flex-wrap items-center gap-2" onSubmit={submit}>
							<Input
								ref={inputRef}
								className="min-w-40 flex-1"
								aria-label={t("dashboard.assistant.inputLabel")}
								placeholder={t("dashboard.assistant.inputLabel")}
								value={question}
								onChange={(event) => setQuestion(event.target.value)}
							/>
							<Button type="submit" variant="secondary" disabled={!question.trim() || pending}>
								{t("dashboard.assistant.send")}
								<Send aria-hidden="true" />
							</Button>
						</form>

						{failure ? (
							<>
								<WidgetNote role="alert">
									{failure.reason === "not_linked"
										? t("dashboard.assistant.notLinked")
										: failure.reason === "unreachable"
											? t("dashboard.assistant.unreachable", { detail: failure.detail })
											: t("dashboard.assistant.failed", { detail: failure.detail })}
								</WidgetNote>
								<div className="flex flex-wrap gap-2">
									<Button variant="quiet" size="sm" onClick={retry} disabled={pending}>
										{t("dashboard.assistant.retry")}
									</Button>
									{failure.reason === "not_linked" || failure.reason === "unreachable" ? (
										<Button variant="quiet" size="sm" onClick={() => openGlobalSettings("localProviders")}>
											{t("dashboard.assistant.openLocalSettings")}
										</Button>
									) : null}
								</div>
							</>
						) : null}
					</>
				) : null}
			</DashboardWidget>
		);
	},
);
