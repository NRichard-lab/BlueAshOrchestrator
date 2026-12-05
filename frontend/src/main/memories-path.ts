import path from "node:path";

/** Marker file that identifies a folder as a Memories home (see backend/internal/memories). */
export const MEMORIES_MARKER_FILE = "blueash-memories.json";

/**
 * Returns the Memories home that `target` is, or is inside, or null. `hasMarker` reports whether a
 * directory holds the marker; it is injected so this stays a pure path walk.
 */
export function memoriesHomeOf(target: string, hasMarker: (dir: string) => boolean): string | null {
	let dir = path.resolve(target);
	for (;;) {
		if (hasMarker(dir)) return dir;
		const parent = path.dirname(dir);
		if (parent === dir) return null;
		dir = parent;
	}
}
