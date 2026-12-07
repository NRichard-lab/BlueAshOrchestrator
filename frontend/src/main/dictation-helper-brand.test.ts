import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { brandedPlist } from "../../scripts/build-dictation-helper.mjs";

// macOS reads the helper's Info.plist to label it in System Settings > Privacy
// & Security and to write the microphone and speech-recognition prompts. The
// plist used to be copied verbatim, so on a Blue Ash AI build macOS asked for
// the microphone on behalf of "Orchestrator".
//
// The build runs only on macOS; this covers the transform itself, which is the
// part that can be wrong on any platform.
const plist = readFileSync(
	path.resolve(__dirname, "../../native/dictation-helper/Info.plist"),
	"utf8",
);

const valueOf = (text: string, key: string): string => {
	const at = text.indexOf(`<key>${key}</key>`);
	const open = text.indexOf("<string>", at);
	return text.slice(open + "<string>".length, text.indexOf("</string>", open));
};

describe("dictation helper Info.plist", () => {
	it("names this product everywhere macOS shows it to a person", () => {
		const branded = brandedPlist(plist, "Blue Ash AI");

		expect(valueOf(branded, "CFBundleName")).toBe("Blue Ash AI");
		expect(valueOf(branded, "CFBundleDisplayName")).toBe("Blue Ash AI");
		expect(valueOf(branded, "NSMicrophoneUsageDescription")).toBe("Blue Ash AI uses the microphone to dictate messages.");
		expect(valueOf(branded, "NSSpeechRecognitionUsageDescription")).toBe("Blue Ash AI turns your speech into message text.");
	});

	it("leaves the bundle's identity alone", () => {
		const branded = brandedPlist(plist, "Blue Ash AI");

		// The executable's name is a path component the app resolves, and the
		// identifier is what macOS remembers a granted permission against.
		// Renaming either would move the bundle or drop the user's grants.
		expect(valueOf(branded, "CFBundleExecutable")).toBe("Orchestrator");
		expect(valueOf(branded, "CFBundleIdentifier")).toBe("dev.agent-orchestrator.desktop.dictation");
	});

	it("leaves an upstream build byte for byte", () => {
		expect(brandedPlist(plist, "Orchestrator")).toBe(plist);
	});
});
