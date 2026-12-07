import { useId, type ReactNode } from "react";
import { cn } from "../../lib/utils";
import { Pressable } from "../ui/pressable";

/**
 * One dashboard widget: a filled surface with no outline, a title row, and
 * whatever the widget shows. It is its own size container, so a widget lays
 * itself out by the room it was given, not by the window's width.
 */
export function DashboardWidget({
	icon,
	title,
	action,
	className,
	children,
}: {
	icon: ReactNode;
	title: string;
	/** One quiet action at the title's trailing edge. */
	action?: ReactNode;
	className?: string;
	children: ReactNode;
}) {
	const titleId = useId();
	return (
		<section aria-labelledby={titleId} className={cn("@container flex min-w-0 flex-col gap-3 rounded-lg bg-card p-4", className)}>
			<header className="flex min-h-7 items-center gap-2">
				<span aria-hidden="true" className="flex shrink-0 text-muted-foreground [&_svg]:size-icon-md">
					{icon}
				</span>
				<h3 id={titleId} className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">
					{title}
				</h3>
				{action}
			</header>
			{children}
		</section>
	);
}

/** The widget's headline number with what it counts. */
export function WidgetFigure({ value, label }: { value: number; label: string }) {
	return (
		<p className="flex items-baseline gap-2">
			<span className="text-heading-lg font-semibold tabular-nums text-foreground">{value}</span>
			<span className="text-xs text-muted-foreground">{label}</span>
		</p>
	);
}

/** A small labelled count; the mark beside the label carries the state's color, the label its meaning. */
export function WidgetStat({ label, value, markClassName }: { label: string; value: number; markClassName?: string }) {
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<dt className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
				{markClassName ? <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full", markClassName)} /> : null}
				<span className="min-w-0 truncate">{label}</span>
			</dt>
			<dd className="text-sm font-medium tabular-nums text-foreground">{value}</dd>
		</div>
	);
}

/** Two counts across in a tight widget, four once there is room. */
export function WidgetStats({ children }: { children: ReactNode }) {
	return <dl className="grid grid-cols-2 gap-x-4 gap-y-2 border-t border-border pt-3 @lg:grid-cols-4">{children}</dl>;
}

export function WidgetList({ label, children }: { label: string; children: ReactNode }) {
	return (
		<ul aria-label={label} className="-mx-2 flex flex-col">
			{children}
		</ul>
	);
}

/** A row that opens something. Plain rows (nothing to open) render the same line without the button. */
export function WidgetRow({ onOpen, children }: { onOpen?: () => void; children: ReactNode }) {
	const layout = "flex min-h-8 w-full min-w-0 items-center gap-3 rounded-md px-2 py-1.5";
	return (
		<li>
			{onOpen ? (
				<Pressable onClick={onOpen} className={cn(layout, "hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring")}>
					{children}
				</Pressable>
			) : (
				<div className={layout}>{children}</div>
			)}
		</li>
	);
}

export function WidgetNote({ children, role }: { children: ReactNode; role?: "alert" | "status" }) {
	return (
		<p role={role} className={cn("text-xs", role === "alert" ? "text-destructive" : "text-muted-foreground")}>
			{children}
		</p>
	);
}
