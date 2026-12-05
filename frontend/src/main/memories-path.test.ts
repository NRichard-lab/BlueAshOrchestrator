import path from "node:path";
import { describe, expect, it } from "vitest";
import { memoriesHomeOf } from "./memories-path";

describe("memoriesHomeOf", () => {
	const home = path.resolve("/users/me/AppData/Local/BlueAshAI/Memories");
	const hasMarker = (dir: string) => dir === home;

	it("accepts the home and anything inside it", () => {
		expect(memoriesHomeOf(home, hasMarker)).toBe(home);
		expect(memoriesHomeOf(path.join(home, "library", "project-x", "m1", "report.html"), hasMarker)).toBe(home);
	});

	it("refuses paths outside a Memories home", () => {
		expect(memoriesHomeOf(path.dirname(home), hasMarker)).toBeNull();
		expect(memoriesHomeOf(path.resolve("/windows/system32"), hasMarker)).toBeNull();
		// A sibling whose name merely starts with the home's name is not inside it.
		expect(memoriesHomeOf(`${home}-other`, hasMarker)).toBeNull();
		// ".." segments are resolved before the walk.
		expect(memoriesHomeOf(path.join(home, "..", "..", "secrets"), hasMarker)).toBeNull();
	});
});
