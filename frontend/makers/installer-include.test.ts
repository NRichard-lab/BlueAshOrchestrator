import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { resolveTestIdentity, testInstallerInclude } from "./test-identity";

// The include decides what an uninstall, and therefore every upgrade, does to user state. These
// checks pin its invariants; the behaviour itself is exercised on real installers by
// scripts/nsis-state-harness.mjs.
const include = readFileSync(path.join(__dirname, "..", "resources", "installer.nsh"), "utf8");
const templates = path.join(__dirname, "..", "node_modules", "app-builder-lib", "templates", "nsis");
const template = (file: string) => readFileSync(path.join(templates, file), "utf8");

function macro(name: string): string {
	const match = new RegExp(`^!macro ${name}\\b[^\\n]*\\n([\\s\\S]*?)^!macroend`, "m").exec(include);
	if (!match) throw new Error(`installer.nsh has no ${name} macro`);
	// Comments describe what the code must not do; only the code counts.
	return match[1]
		.split("\n")
		.filter((line) => !line.trim().startsWith(";"))
		.join("\n");
}

describe("installer.nsh state preservation", () => {
	it("never moves, renames or recursively deletes state when removing files", () => {
		const remove = macro("customRemoveFiles");
		expect(remove).not.toMatch(/\bRename\b/);
		expect(remove).not.toContain("$PLUGINSDIR");
		expect(remove).not.toMatch(/RMDir\s+\/r/);
		expect(remove).toContain("Call un.baRemoveProgramFiles");

		const header = macro("customHeader");
		const removal = header.slice(header.indexOf("Function un.baRemoveProgramFiles"), header.indexOf("FunctionEnd", header.indexOf("Function un.baRemoveProgramFiles")));
		for (const name of ["data", "electron", "ao-home.json"]) expect(removal).toContain(`StrCmp $R1 "${name}" next`);
		// Recursive removal only ever targets one named child of the install folder.
		expect(removal.match(/RMDir\s+\/r\s+(\S+)/g)).toEqual(['RMDir /r "$INSTDIR\\$R1"']);
	});

	it("keeps an existing ao-home.json and writes the default one atomically", () => {
		const install = macro("customInstall");
		expect(install).not.toMatch(/FileOpen \$\d "\$INSTDIR\\ao-home\.json" w/);
		expect(install).toContain('FileOpen $0 "$INSTDIR\\ao-home.json.new" w');
		expect(install).toContain('Rename "$INSTDIR\\ao-home.json.new" "$INSTDIR\\ao-home.json"');
		expect(install).toContain('WriteRegStr SHELL_CONTEXT "${INSTALL_REGISTRY_KEY}" "PreservesState" "1"');
	});

	it("protects state from a previous version's uninstaller on both install paths", () => {
		// Normal path: after the app-running check, before the old uninstaller.
		expect(macro("customCheckAppRunning")).toMatch(/_CHECK_APP_RUNNING[\s\S]*Call baGuardLegacyState/);
		// Elevated inner instance: the template skips the app-running check there.
		expect(macro("customHeader")).toMatch(/\$\{If\} \$\{UAC_IsInnerInstance\}\s+Call baGuardLegacyState/);
		// State goes back as soon as the old uninstaller returns, whatever its result.
		for (const hook of ["customUnInstallCheck", "customUnInstallCheckCurrentUser"]) expect(macro(hook)).toContain("baAfterOldUninstall");
		expect(macro("baAfterOldUninstall")).toMatch(/Call baRestoreState[\s\S]*SetErrorLevel 2/);
		// The stash is a sibling of the install folder, so it is always on the same volume.
		expect(include).toContain('StrCpy $R8 "$R9${BA_STASH_SUFFIX}"');
		expect(include).not.toMatch(/Rename[^\n]*\$(PLUGINSDIR|TEMP)/);
	});

	it("still carries the test-identity pin", () => {
		const identity = resolveTestIdentity({ AO_TEST_IDENTITY: "upd1a2" })!;
		const test = testInstallerInclude(identity, include);
		expect(test).toContain('"$INSTDIR\\ao-instance.json" w');
		expect(test.indexOf("ao-instance.json")).toBeGreaterThan(test.indexOf("!macro customInstall"));
	});
});

// The include reaches into electron-builder's templates. A dependency bump that renames any of
// these must fail here, not in a release build.
describe("electron-builder NSIS template contract", () => {
	it("still offers the hooks and helpers installer.nsh uses", () => {
		const single = template("include/allowOnlyOneInstallerInstance.nsh");
		expect(single).toContain("!ifmacrodef customCheckAppRunning");
		expect(single).toContain("!macro _CHECK_APP_RUNNING");
		expect(single).toContain("!macro IS_POWERSHELL_AVAILABLE");
		expect(single).toMatch(/!ifmacrondef customCheckAppRunning\s+!include "getProcessInfo\.nsh"\s+Var pid/);

		const util = template("include/installUtil.nsh");
		expect(util).toContain("!ifmacrodef customUnInstallCheck\n");
		expect(util).toContain("!ifmacrodef customUnInstallCheckCurrentUser");
		expect(util).toContain("Function GetInQuotes");
		expect(util).toContain("Function GetFileParent");
		// The old uninstaller's exit code is in $R0 and a launch failure is in the error flag.
		expect(util).toContain("ExecWait '\"$uninstallerFileNameTemp\" /S /KEEP_APP_DATA $0 _?=$installationDir' $R0");

		const section = template("installSection.nsh");
		const check = section.indexOf("!insertmacro CHECK_APP_RUNNING");
		const uninstall = section.indexOf("!insertmacro uninstallOldVersion SHELL_CONTEXT");
		const result = section.indexOf("!insertmacro handleUninstallResult SHELL_CONTEXT");
		const custom = section.indexOf("!insertmacro customInstall");
		expect(check).toBeGreaterThan(-1);
		expect(check).toBeLessThan(uninstall);
		expect(uninstall).toBeLessThan(result);
		expect(result).toBeLessThan(custom);
		// The only path that skips the check is the elevated inner instance.
		expect(section).toMatch(/\$\{ifNot\} \$\{UAC_IsInnerInstance\}\s+!insertmacro CHECK_APP_RUNNING/);

		expect(template("installer.nsi")).toContain("!ifmacrodef customHeader");
		expect(template("uninstaller.nsh")).toContain("!ifmacrodef customRemoveFiles");
		expect(template("multiUser.nsh")).toContain('!define /ifndef INSTALL_REGISTRY_KEY "Software\\${APP_GUID}"');
	});
});
