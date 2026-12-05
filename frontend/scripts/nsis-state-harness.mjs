// Real Windows NSIS state-preservation test on isolated, test-identity installs.
//
//   node scripts/nsis-state-harness.mjs --id <id> --fixed <fixed Setup exe> [--legacy <unfixed Setup exe>]
//        --root <new empty lab dir> --out <report dir> [--only name,name]
//
// It checks that install, upgrade, uninstall and reinstall leave the three state entries beside the
// executable (data\, electron\, ao-home.json) byte-identical, including when a file is locked, when
// %TEMP% is on another volume than --root, when Settings pointed ao-home.json at a custom root, and
// when an earlier setup run was interrupted. With --legacy (an installer built before the fix) it
// also reproduces the two original defects and tests the upgrade away from that version.
//
// What is REAL: the NSIS installers and uninstallers (built by build-test-installers.mjs), run
// silently; the files they create and remove; the registry keys they write.
// What is test-scoped: the build identity (makers/test-identity.ts), so the exe name, appId, install
// registry key and product name cannot match an installed app. The app itself is never launched.
//
// Safety (installed apps must be untouched):
//   * --root must be new or empty and must not overlap any registered install location;
//   * only installers named for the test identity are run, and only an uninstaller inside --root;
//   * every registered install that has an ao-home.json is snapshotted (registry values, marker and
//     exe hashes, top-level entries, running processes) before the run and compared after every
//     scenario; any difference stops the run;
//   * registry cleanup removes only leaf keys that provably belong to this test;
//   * the only processes this script ends are lock holders it started itself;
//   * every process that touches the lab is recorded, and none may run from an installed app.
import { spawn } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import { chmodSync, createReadStream, existsSync, mkdirSync, readdirSync, readFileSync, renameSync, rmSync, statSync, truncateSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, parse, relative, resolve, sep } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const STATE = ["data", "electron", "ao-home.json"];
const STASH_SUFFIX = "-preserved-state";
const LAB_MARKER = ".nsis-state-lab";
const arg = (n) => { const i = process.argv.indexOf(`--${n}`); return i >= 0 ? process.argv[i + 1] : undefined; };
const step = (m) => process.stderr.write(`[state ${new Date().toISOString()}] ${m}\n`);
const under = (child, parent) => { const r = relative(resolve(parent), resolve(child)); return r === "" || (!r.startsWith("..") && !parse(r).root); };
const lower = (s) => String(s ?? "").toLowerCase();

function exec(cmd, args, opts = {}) {
	return new Promise((res) => {
		const started = Date.now();
		const c = spawn(cmd, args, { stdio: ["ignore", "pipe", "pipe"], ...opts });
		let out = "";
		c.stdout.on("data", (d) => { out += d; });
		c.stderr.on("data", (d) => { out += d; });
		c.on("error", (e) => res({ code: -1, out: String(e), ms: Date.now() - started }));
		c.on("close", (code) => res({ code, out, ms: Date.now() - started }));
	});
}
const ps = (script) => exec("powershell", ["-NoProfile", "-NonInteractive", "-Command", script]);
async function psJson(script) {
	const r = await ps(`${script} | ConvertTo-Json -Compress -Depth 4`);
	const text = r.out.trim();
	if (!text) return [];
	const parsed = JSON.parse(text);
	return Array.isArray(parsed) ? parsed : [parsed];
}

function sha256(file) {
	return new Promise((res, rej) => {
		const h = createHash("sha256");
		createReadStream(file).on("data", (d) => h.update(d)).on("end", () => res(h.digest("hex"))).on("error", rej);
	});
}

/** { "rel/path": "<sha256> <size>" } for every file below dir; directories as "dir". */
async function manifest(dir) {
	const out = {};
	if (!existsSync(dir)) return out;
	const walk = async (d) => {
		for (const e of readdirSync(d, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name))) {
			const p = join(d, e.name);
			const rel = relative(dir, p).split(sep).join("/");
			if (e.isDirectory()) { out[rel] = "dir"; await walk(p); } else if (e.isFile()) out[rel] = `${await sha256(p)} ${statSync(p).size}`;
		}
	};
	await walk(dir);
	return out;
}
async function stateOf(instDir) {
	const s = {};
	for (const name of STATE) {
		const p = join(instDir, name);
		s[name] = !existsSync(p) ? "absent" : statSync(p).isDirectory() ? await manifest(p) : `${await sha256(p)} ${statSync(p).size}`;
	}
	return s;
}
function diffState(before, after) {
	const problems = [];
	for (const name of Object.keys(before)) {
		const a = before[name];
		const b = after[name];
		if (typeof a === "string" || typeof b === "string") {
			const show = (v) => (typeof v === "string" ? v : `${Object.values(v).filter((x) => x !== "dir").length} files`);
			if (JSON.stringify(a) !== JSON.stringify(b)) problems.push(`${name}: ${show(a)} -> ${show(b)}`);
			continue;
		}
		for (const k of new Set([...Object.keys(a), ...Object.keys(b)])) if (a[k] !== b[k]) problems.push(`${name}/${k}: ${a[k] ?? "absent"} -> ${b[k] ?? "absent"}`);
	}
	return problems;
}
const countFiles = (s) => Object.values(s).reduce((n, v) => n + (typeof v === "string" ? (v === "absent" ? 0 : 1) : Object.values(v).filter((x) => x !== "dir").length), 0);

// ---------- read-only registry / process snapshots ----------
const installKeys = () => psJson("$r=@(); foreach ($h in 'HKCU','HKLM') { Get-ChildItem \"Registry::$h\\Software\" -ErrorAction SilentlyContinue | ForEach-Object { $p = Get-ItemProperty $_.PSPath -ErrorAction SilentlyContinue; if ($p.InstallLocation) { $r += [pscustomobject]@{ hive=$h; key=$_.PSChildName; InstallLocation=[string]$p.InstallLocation; PreservesState=[string]$p.PreservesState } } } }; $r");
const uninstallKeys = () => psJson("Get-ChildItem 'Registry::HKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall' -ErrorAction SilentlyContinue | ForEach-Object { $p = Get-ItemProperty $_.PSPath; [pscustomobject]@{ key=$_.PSChildName; DisplayName=[string]$p.DisplayName; DisplayVersion=[string]$p.DisplayVersion; UninstallString=[string]$p.UninstallString } }");
const processes = () => psJson("Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath } | Select-Object ProcessId,ParentProcessId,Name,ExecutablePath,CommandLine");
const protocolHandlers = async () => (await ps("foreach ($k in 'ao-app','blueashai') { $k + '=' + (Get-ItemProperty \"Registry::HKEY_CURRENT_USER\\Software\\Classes\\$k\\shell\\open\\command\" -ErrorAction SilentlyContinue).'(default)' }")).out.trim();
const shortcuts = async (product) => (await ps(`Get-ChildItem -LiteralPath ([Environment]::GetFolderPath('Desktop')),([Environment]::GetFolderPath('Programs')) -Recurse -Filter '*.lnk' -ErrorAction SilentlyContinue | Where-Object { $_.Name -like '${product}*' } | ForEach-Object { $_.FullName }`)).out.trim();

/** The app's own long-lived processes: its executable and the daemon that executable started. CLI calls come and go. */
function appProcesses(procs, dir) {
	const main = procs.filter((p) => lower(dirname(p.ExecutablePath)) === lower(dir));
	const mainPids = new Set(main.map((p) => p.ProcessId));
	const daemons = procs.filter((p) => lower(p.ExecutablePath).startsWith(lower(join(dir, "resources")) + sep) && mainPids.has(p.ParentProcessId));
	return [...main, ...daemons].map((p) => p.ProcessId).sort((a, b) => a - b);
}

/** Everything about the installed (non-test) apps that a test run must not change. */
async function hostSnapshot() {
	const keys = await installKeys();
	const procs = await processes();
	const installs = [];
	for (const k of keys) {
		const dir = k.InstallLocation.replace(/[\\/]+$/, "");
		if (!existsSync(join(dir, "ao-home.json"))) continue;
		const exes = readdirSync(dir).filter((f) => /\.exe$/i.test(f)).sort();
		installs.push({
			hive: k.hive, key: k.key, dir,
			marker: await sha256(join(dir, "ao-home.json")),
			entries: readdirSync(dir).sort(),
			exes: Object.fromEntries(await Promise.all(exes.map(async (f) => [f, `${await sha256(join(dir, f))} ${statSync(join(dir, f)).size}`]))),
			pids: appProcesses(procs, dir),
		});
	}
	return { installKeys: keys, uninstallKeys: await uninstallKeys(), protocolHandlers: await protocolHandlers(), installs };
}
function hostChanges(before, now) {
	const changes = [];
	const strip = (list) => JSON.stringify(list.map((k) => ({ ...k })).sort((a, b) => `${a.hive}${a.key}`.localeCompare(`${b.hive}${b.key}`)));
	if (strip(before.installKeys) !== strip(now.installKeys)) changes.push("install registry keys changed");
	if (strip(before.uninstallKeys) !== strip(now.uninstallKeys)) changes.push("uninstall registry keys changed");
	if (before.protocolHandlers !== now.protocolHandlers) changes.push("protocol handlers changed");
	for (const b of before.installs) {
		const n = now.installs.find((i) => i.dir === b.dir);
		if (!n) { changes.push(`${b.dir}: install or its marker is gone`); continue; }
		if (n.marker !== b.marker) changes.push(`${b.dir}: ao-home.json changed`);
		if (JSON.stringify(n.entries) !== JSON.stringify(b.entries)) changes.push(`${b.dir}: top-level entries changed`);
		if (JSON.stringify(n.exes) !== JSON.stringify(b.exes)) changes.push(`${b.dir}: executables changed`);
		const gone = b.pids.filter((p) => !n.pids.includes(p));
		if (gone.length > 0) changes.push(`${b.dir}: processes ended during the test: ${gone.join(", ")}`);
	}
	return changes;
}

export async function main() {
	const id = arg("id");
	const fixedExe = arg("fixed") && resolve(arg("fixed"));
	const legacyExe = arg("legacy") && resolve(arg("legacy"));
	const only = arg("only")?.split(",").map((s) => s.trim()).filter(Boolean);
	if (!id || !fixedExe || !arg("root") || !arg("out")) throw new Error("usage: --id <id> --fixed <Setup exe> [--legacy <Setup exe>] --root <new lab dir> --out <report dir> [--only a,b]");
	if (process.platform !== "win32") throw new Error("this harness needs Windows");
	const root = resolve(arg("root"));
	// NSIS takes /D= and _?= unquoted and last, so the lab path cannot contain a space.
	if (/\s/.test(root)) throw new Error(`--root must not contain whitespace: ${root}`);
	const out = resolve(arg("out"));
	const product = `AO Update Test ${id}`;
	const exeName = `ao-test-${id}.exe`;
	for (const f of [fixedExe, legacyExe].filter(Boolean)) {
		if (!existsSync(f)) throw new Error(`missing installer ${f}`);
		if (!basename(f).startsWith(`${product} Setup `)) throw new Error(`refusing to run ${f}: not a "${product}" test installer`);
	}

	// ---- isolation preconditions (read-only)
	const hostBefore = await hostSnapshot();
	for (const k of hostBefore.installKeys) {
		const dir = k.InstallLocation.replace(/[\\/]+$/, "");
		if (under(root, dir) || under(dir, root)) throw new Error(`--root ${root} overlaps the registered install ${dir}`);
	}
	if (hostBefore.uninstallKeys.some((k) => k.DisplayName.startsWith(product))) throw new Error(`a "${product}" install is already registered; remove it first`);
	if ((await processes()).some((p) => lower(p.Name) === lower(exeName))) throw new Error(`${exeName} is already running`);
	if (existsSync(root) && readdirSync(root).length > 0) throw new Error(`--root ${root} must be new or empty`);
	mkdirSync(root, { recursive: true });
	writeFileSync(join(root, LAB_MARKER), `${id}\n`);
	mkdirSync(out, { recursive: true });

	const volumeOf = (p) => parse(resolve(p)).root.toLowerCase();
	const crossVolume = volumeOf(root) !== volumeOf(tmpdir());
	const report = {
		startedAt: new Date().toISOString(), id, root, tempDir: tmpdir(), crossVolume,
		installers: {
			fixed: { file: fixedExe, sha256: await sha256(fixedExe), size: statSync(fixedExe).size },
			...(legacyExe ? { legacy: { file: legacyExe, sha256: await sha256(legacyExe), size: statSync(legacyExe).size } } : {}),
		},
		host: { before: hostBefore.installs.map((i) => ({ key: i.key, dir: i.dir, pids: i.pids.length })), protocolHandlers: hostBefore.protocolHandlers },
		scenarios: [],
	};
	step(`lab ${root} (TEMP ${tmpdir()}, cross-volume: ${crossVolume}); watching ${hostBefore.installs.map((i) => i.dir).join(", ") || "no installed apps"}`);

	const holders = [];
	const releaseLocks = async () => { for (const h of holders.splice(0)) { h.kill(); await new Promise((r) => { h.once("close", r); setTimeout(r, 4000); }); } };
	/** Holds one file open (others may read, not write, rename or delete) and keeps its working directory inside dir, as an open terminal or tool would. */
	async function lock(dir, file) {
		const script = `Set-Location -LiteralPath '${dir}'; $f=[IO.File]::Open('${file}','Open','Read','Read'); [Console]::Out.WriteLine('locked'); Start-Sleep -Seconds 900`;
		const h = spawn("powershell", ["-NoProfile", "-NonInteractive", "-Command", script], { stdio: ["ignore", "pipe", "ignore"] });
		holders.push(h);
		await new Promise((res, rej) => { h.stdout.once("data", res); h.once("close", () => rej(new Error("lock holder exited early"))); setTimeout(() => rej(new Error("lock holder timed out")), 20000); });
		return h.pid;
	}

	async function runScenario(name, expectation, body) {
		if (only && !only.includes(name)) return;
		const dir = join(root, name);
		const inst = join(dir, "inst", `ao-test-${id}`);
		const sc = { name, expectation, instDir: inst, commands: [], checks: [], processes: [] };
		report.scenarios.push(sc);
		step(`== ${name}: ${expectation}`);
		const check = (label, ok, detail) => { sc.checks.push({ check: label, ok: Boolean(ok), ...(detail === undefined ? {} : { detail }) }); step(`   ${ok ? "ok  " : "FAIL"} ${label}${ok ? "" : ` ${JSON.stringify(detail ?? "").slice(0, 300)}`}`); };
		const sampler = setInterval(async () => {
			for (const p of await processes()) {
				const touchesLab = under(p.ExecutablePath, root) || lower(p.CommandLine).includes(lower(root)) || lower(p.Name).startsWith(lower(product));
				if (touchesLab && p.ProcessId !== process.pid && !sc.processes.includes(p.ExecutablePath)) sc.processes.push(p.ExecutablePath);
			}
		}, 1000);
		const ctx = {
			dir, inst, check,
			stash: `${inst}${STASH_SUFFIX}`,
			async install(exe, args = ["/S", `/D=${inst}`]) {
				const r = await exec(exe, args);
				sc.commands.push({ cmd: `"${exe}" ${args.join(" ")}`, exit: r.code, ms: r.ms });
				step(`   install ${basename(exe)} ${args.join(" ")} -> exit ${r.code} (${r.ms} ms)`);
				return r.code;
			},
			/**
			 * In place (`_?=`) the uninstaller waits and returns its exit code, but cannot delete its own exe.
			 * With { asWindows: true } it starts the way Apps & Features starts it: it copies itself to %TEMP%,
			 * returns at once, and the copy does the work; this waits for that copy to end.
			 */
			async uninstall(extra = [], { asWindows = false } = {}) {
				const found = existsSync(inst) ? readdirSync(inst).filter((f) => /^Uninstall .*\.exe$/i.test(f)) : [];
				if (found.length !== 1 || !found[0].includes(`ao-test-${id}`) || !under(join(inst, found[0]), root)) throw new Error(`uninstaller not uniquely identified in ${inst}: ${JSON.stringify(found)}`);
				const args = asWindows ? ["/S", ...extra] : ["/S", ...extra, `_?=${inst}`];
				const r = await exec(join(inst, found[0]), args);
				if (asWindows) {
					const started = Date.now();
					await sleep(1500);
					while (Date.now() - started < 120000 && (await processes()).some((p) => lower(p.CommandLine).includes(lower(`_?=${inst}`)))) await sleep(1000);
					r.ms += Date.now() - started;
				}
				sc.commands.push({ cmd: `"${join(inst, found[0])}" ${args.join(" ")}`, exit: r.code, ms: r.ms });
				step(`   uninstall ${args.join(" ")} -> exit ${r.code} (${r.ms} ms)`);
				return r.code;
			},
			/** Disposable user state of every awkward kind, plus its manifest. */
			async seed(target = inst) {
				const data = join(target, "data");
				const w = (rel, content) => { const p = join(data, rel); mkdirSync(dirname(p), { recursive: true }); writeFileSync(p, content); return p; };
				w("ao.db", randomBytes(1024 * 1024));
				w("ao.db-wal", randomBytes(64 * 1024));
				w("search.db", randomBytes(200 * 1024));
				w("share-links.json", JSON.stringify({ links: [{ id: "s1", url: "https://example.invalid/s/abc" }] }));
				w("artifacts/session-1/report.html", "<!doctype html><title>report</title><p>kept</p>");
				w("artifacts/session-1/.versions/blobs/ab/abcdef", randomBytes(4096));
				w("artifacts/session-1/empty.bin", "");
				w("artifacts/session-2/ümläut 日本語.md", "# unicode name\n");
				w(`artifacts/session-2/${"deep/".repeat(12)}leaf.txt`, "deep\n");
				w("worktrees/w1/README.md", "worker workspace\n");
				chmodSync(w("worktrees/w1/read-only.txt", "read only\n"), 0o444);
				mkdirSync(join(target, "electron", "Local Storage"), { recursive: true });
				writeFileSync(join(target, "electron", "Local State"), JSON.stringify({ seeded: true }));
				writeFileSync(join(target, "electron", "Local Storage", "000003.log"), randomBytes(8192));
				return stateOf(target);
			},
			state: () => stateOf(inst),
			async registry() {
				const mine = (await uninstallKeys()).filter((k) => k.DisplayName.startsWith(product));
				const keys = (await installKeys()).filter((k) => under(k.InstallLocation, root));
				return { uninstall: mine, install: keys };
			},
			async expectUnchanged(label, before, dirOverride) {
				const after = dirOverride ? await stateOf(dirOverride) : await stateOf(inst);
				const problems = diffState(before, after);
				check(`${label}: ${countFiles(before)} state files byte-identical`, problems.length === 0, problems.slice(0, 12));
			},
			lock,
			releaseLocks,
		};
		try {
			await body(ctx);
		} catch (err) {
			sc.error = String(err?.stack ?? err);
			check("scenario completed", false, sc.error);
		} finally {
			clearInterval(sampler);
			await releaseLocks();
			sc.cleanup = await cleanup(inst, dir);
			const changes = hostChanges(hostBefore, await hostSnapshot());
			check("installed apps untouched (registry, markers, executables, processes, handlers)", changes.length === 0, changes);
			const links = await shortcuts(product);
			check("no shortcuts created in the user profile", links === "", links);
			const fromInstalledApp = sc.processes.filter((p) => hostBefore.installs.some((i) => under(p, i.dir)));
			check(`none of the ${sc.processes.length} process images that touched the lab belongs to an installed app`, fromInstalledApp.length === 0, fromInstalledApp);
			sc.passed = sc.checks.every((c) => c.ok);
			if (changes.length > 0) throw new Error(`an installed app changed during ${name}: ${changes.join("; ")}`);
		}
	}

	/** Removes this scenario's install and registry keys; never anything outside --root. */
	async function cleanup(inst, dir) {
		const log = {};
		const unins = existsSync(inst) ? readdirSync(inst).filter((f) => /^Uninstall .*\.exe$/i.test(f) && f.includes(`ao-test-${id}`)) : [];
		if (unins.length === 1 && under(join(inst, unins[0]), root)) log.uninstallExit = (await exec(join(inst, unins[0]), ["/S", `_?=${inst}`])).code;
		for (const k of (await uninstallKeys()).filter((x) => x.DisplayName.startsWith(product))) {
			if (!lower(k.UninstallString).includes(lower(root))) { log.notMine = [...(log.notMine ?? []), k.key]; continue; }
			const r = await ps(`$u='Registry::HKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\${k.key}'; if (@(Get-ChildItem $u).Count -eq 0) { Remove-Item $u; 'removed' } else { 'has-subkeys' }`);
			log.removedUninstallKey = { key: k.key, result: r.out.trim() };
		}
		for (const k of (await installKeys()).filter((x) => x.hive === "HKCU" && under(x.InstallLocation, root))) {
			const r = await ps(`$s='Registry::HKEY_CURRENT_USER\\Software\\${k.key}'; if (@(Get-ChildItem $s).Count -eq 0) { Remove-Item $s; 'removed' } else { 'has-subkeys' }`);
			log.removedInstallKey = { key: k.key, result: r.out.trim() };
		}
		log.registryLeft = [...(await uninstallKeys()).filter((x) => x.DisplayName.startsWith(product)).map((x) => x.key), ...(await installKeys()).filter((x) => under(x.InstallLocation, root)).map((x) => x.key)];
		if (under(dir, root) && existsSync(join(root, LAB_MARKER))) { try { rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 500 }); } catch (e) { log.rmError = String(e.message); } }
		log.dirRemoved = !existsSync(dir);
		return log;
	}

	const readMarker = (inst) => (existsSync(join(inst, "ao-home.json")) ? readFileSync(join(inst, "ao-home.json"), "utf8") : null);
	const defaultMarker = (text) => { try { const m = JSON.parse(text); return m.dataDir === "data" && m.electronDir === "electron"; } catch { return false; } };
	/** What Settings > storage location writes: absolute paths outside the install folder. */
	function writeCustomMarker(inst, custom) {
		mkdirSync(join(custom, "data", "worktrees"), { recursive: true });
		mkdirSync(join(custom, "electron"), { recursive: true });
		const body = `${JSON.stringify({ version: 1, dataDir: join(custom, "data"), electronDir: join(custom, "electron"), workspaceDir: join(custom, "data", "worktrees") }, null, 2)}\n`;
		const marker = join(inst, "ao-home.json");
		writeFileSync(`${marker}.tmp`, body);
		renameSync(`${marker}.tmp`, marker);
		return body;
	}

	try {
		// ================= fixed installer =================
		await runScenario("fixed-install-upgrade-uninstall-reinstall", "state survives a reinstall over itself, an --updated upgrade, an uninstall and a reinstall", async (c) => {
			c.check("fresh install exits 0", (await c.install(fixedExe)) === 0);
			c.check("executable installed", existsSync(join(c.inst, exeName)));
			c.check("default marker written", defaultMarker(readMarker(c.inst)), readMarker(c.inst));
			const reg = await c.registry();
			c.check("exactly one uninstall key, pointing into the lab", reg.uninstall.length === 1 && lower(reg.uninstall[0].UninstallString).includes(lower(root)), reg.uninstall);
			c.check("install key records PreservesState=1", reg.install.length === 1 && reg.install[0].PreservesState === "1", reg.install);
			const before = await c.seed();
			c.check("reinstall over itself exits 0", (await c.install(fixedExe)) === 0);
			await c.expectUnchanged("after reinstall over itself", before);
			c.check("auto-update form (--updated /S, no /D) exits 0", (await c.install(fixedExe, ["--updated", "/S"])) === 0);
			await c.expectUnchanged("after --updated upgrade", before);
			c.check("executable present after upgrade", existsSync(join(c.inst, exeName)));
			c.check("uninstall exits 0", (await c.uninstall()) === 0);
			await c.expectUnchanged("after uninstall", before);
			const left = readdirSync(c.inst).sort();
			c.check("in-place uninstall left only state and its own running exe", JSON.stringify(left) === JSON.stringify([`Uninstall ao-test-${id}.exe`, ...STATE].sort()), left);
			const regAfter = await c.registry();
			c.check("uninstall removed its registry keys", regAfter.uninstall.length === 0 && regAfter.install.length === 0, regAfter);
			c.check("no stash folder left", !existsSync(c.stash));
			c.check("reinstall exits 0", (await c.install(fixedExe)) === 0);
			await c.expectUnchanged("after reinstall", before);
			c.check("uninstall with --delete-app-data exits 0", (await c.uninstall(["--delete-app-data"])) === 0);
			await c.expectUnchanged("after uninstall --delete-app-data", before);
			c.check("reinstall exits 0", (await c.install(fixedExe)) === 0);
			c.check("uninstall started the way Windows starts it exits 0", (await c.uninstall([], { asWindows: true })) === 0);
			await c.expectUnchanged("after Windows-style uninstall", before);
			const leftAfter = readdirSync(c.inst).sort();
			c.check("Windows-style uninstall removed every program entry and nothing else", JSON.stringify(leftAfter) === JSON.stringify([...STATE].sort()), leftAfter);
			c.check("registry keys removed", (await c.registry()).uninstall.length === 0 && (await c.registry()).install.length === 0);
		});

		await runScenario("fixed-locked-state", "a locked file and a working directory inside data\\ cannot cost any state on upgrade or uninstall", async (c) => {
			c.check("fresh install exits 0", (await c.install(fixedExe)) === 0);
			const before = await c.seed();
			const pid = await c.lock(join(c.inst, "data", "worktrees", "w1"), join(c.inst, "data", "ao.db"));
			c.check("lock holder running outside the lab root", pid > 0);
			c.check("upgrade with locked state exits 0", (await c.install(fixedExe, ["--updated", "/S"])) === 0);
			await c.expectUnchanged("after upgrade with locked state", before);
			c.check("no stash folder created (fixed uninstaller needs none)", !existsSync(c.stash));
			c.check("uninstall with locked state exits 0", (await c.uninstall()) === 0);
			await c.expectUnchanged("after uninstall with locked state", before);
			await c.releaseLocks();
		});

		await runScenario("fixed-custom-root", "a storage location chosen in Settings survives upgrade, uninstall and reinstall", async (c) => {
			c.check("fresh install exits 0", (await c.install(fixedExe)) === 0);
			const custom = join(c.dir, "custom store");
			const markerText = writeCustomMarker(c.inst, custom);
			const customBefore = await c.seed(custom);
			const instBefore = await c.state();
			c.check("upgrade exits 0", (await c.install(fixedExe, ["--updated", "/S"])) === 0);
			c.check("marker byte-identical after upgrade", readMarker(c.inst) === markerText, readMarker(c.inst));
			await c.expectUnchanged("custom store after upgrade", customBefore, custom);
			await c.expectUnchanged("install-folder state after upgrade", instBefore);
			c.check("uninstall exits 0", (await c.uninstall()) === 0);
			c.check("marker byte-identical after uninstall", readMarker(c.inst) === markerText, readMarker(c.inst));
			await c.expectUnchanged("custom store after uninstall", customBefore, custom);
			c.check("reinstall exits 0", (await c.install(fixedExe)) === 0);
			c.check("marker byte-identical after reinstall", readMarker(c.inst) === markerText, readMarker(c.inst));
			await c.expectUnchanged("custom store after reinstall", customBefore, custom);
		});

		await runScenario("fixed-empty-marker", "an empty marker is repaired to the default; state is kept", async (c) => {
			c.check("fresh install exits 0", (await c.install(fixedExe)) === 0);
			await c.seed();
			truncateSync(join(c.inst, "ao-home.json"), 0);
			const before = { data: await manifest(join(c.inst, "data")), electron: await manifest(join(c.inst, "electron")) };
			c.check("reinstall exits 0", (await c.install(fixedExe)) === 0);
			c.check("empty marker replaced by the default", defaultMarker(readMarker(c.inst)), readMarker(c.inst));
			const after = { data: await manifest(join(c.inst, "data")), electron: await manifest(join(c.inst, "electron")) };
			c.check("data and electron byte-identical", diffState(before, after).length === 0, diffState(before, after).slice(0, 12));
		});

		await runScenario("fixed-interrupted-stash", "state left in the stash by an interrupted setup is put back; a conflict stops setup without touching either copy", async (c) => {
			c.check("fresh install exits 0", (await c.install(fixedExe)) === 0);
			const before = await c.seed();
			mkdirSync(c.stash);
			for (const name of STATE) renameSync(join(c.inst, name), join(c.stash, name));
			c.check("setup with stashed state exits 0", (await c.install(fixedExe)) === 0);
			await c.expectUnchanged("after recovery from the stash", before);
			c.check("stash folder removed", !existsSync(c.stash));
			// Conflict: a stash AND fresh state in the install folder. Nothing may be merged or overwritten.
			mkdirSync(join(c.stash, "data"), { recursive: true });
			writeFileSync(join(c.stash, "data", "ao.db"), "stashed copy");
			const stashBefore = await manifest(c.stash);
			const code = await c.install(fixedExe);
			c.check("setup stops with exit 3 on a conflict", code === 3, code);
			await c.expectUnchanged("install-folder state after refused setup", before);
			const stashAfter = await manifest(c.stash);
			c.check("stashed copy untouched", JSON.stringify(stashBefore) === JSON.stringify(stashAfter), stashAfter);
			rmSync(c.stash, { recursive: true, force: true });
		});

		// ================= installer built before the fix =================
		if (legacyExe) {
			await runScenario("legacy-uninstall-reproduction", `EVIDENCE of the original defect: the unfixed uninstaller ${crossVolume ? "loses state when %TEMP% is on another volume" : "keeps state on the same volume as %TEMP%"}`, async (c) => {
				c.check("legacy install exits 0", (await c.install(legacyExe)) === 0);
				const before = await c.seed();
				const code = await c.uninstall();
				const problems = diffState(before, await c.state());
				c.check("legacy uninstall ran", code === 0, code);
				report.legacyUninstall = { crossVolume, exit: code, filesBefore: countFiles(before), filesLostOrChanged: problems.length, sample: problems.slice(0, 6) };
				c.check(crossVolume ? "defect reproduced: state was destroyed" : "control: state kept on the same volume", crossVolume ? problems.length > 0 : problems.length === 0, problems.slice(0, 6));
			});

			await runScenario("legacy-locked-uninstall-reproduction", "EVIDENCE of the original defect: with a file in use the unfixed uninstaller destroys the rest of the state", async (c) => {
				c.check("legacy install exits 0", (await c.install(legacyExe)) === 0);
				const before = await c.seed();
				await c.lock(join(c.inst, "data", "worktrees", "w1"), join(c.inst, "data", "ao.db"));
				const code = await c.uninstall();
				const problems = diffState(before, await c.state());
				report.legacyLockedUninstall = { exit: code, filesBefore: countFiles(before), filesLostOrChanged: problems.length, sample: problems.slice(0, 6) };
				c.check("defect reproduced: state was destroyed around the locked file", problems.length > 0, problems.slice(0, 6));
				await c.releaseLocks();
			});

			await runScenario("legacy-reinstall-custom-marker-reproduction", "EVIDENCE of the original defect: the unfixed installer resets a storage location chosen in Settings", async (c) => {
				c.check("legacy install exits 0", (await c.install(legacyExe)) === 0);
				const markerText = writeCustomMarker(c.inst, join(c.dir, "custom store"));
				c.check("legacy reinstall exits 0", (await c.install(legacyExe)) === 0);
				report.legacyMarkerReset = { before: markerText, after: readMarker(c.inst) };
				c.check("defect reproduced: marker was reset to the default", readMarker(c.inst) !== markerText && defaultMarker(readMarker(c.inst)), readMarker(c.inst));
			});

			for (const form of [{ name: "legacy-to-fixed-upgrade", args: null, label: "/S /D=" }, { name: "legacy-to-fixed-auto-update", args: ["--updated", "/S"], label: "--updated /S" }]) {
				await runScenario(form.name, `upgrading from the unfixed version (${form.label}) keeps all state${crossVolume ? " with %TEMP% on another volume" : ""}`, async (c) => {
					c.check("legacy install exits 0", (await c.install(legacyExe)) === 0);
					const regLegacy = await c.registry();
					c.check("legacy install has no PreservesState value", regLegacy.install.length === 1 && regLegacy.install[0].PreservesState === "", regLegacy.install);
					const before = await c.seed();
					c.check("upgrade to fixed exits 0", (form.args ? await c.install(fixedExe, form.args) : await c.install(fixedExe)) === 0);
					await c.expectUnchanged("after upgrade from the unfixed version", before);
					c.check("stash folder removed", !existsSync(c.stash));
					c.check("executable present", existsSync(join(c.inst, exeName)));
					const reg = await c.registry();
					c.check("install key now records PreservesState=1", reg.install.length === 1 && reg.install[0].PreservesState === "1", reg.install);
				});
			}

			await runScenario("legacy-to-fixed-custom-root", "upgrading from the unfixed version keeps a storage location chosen in Settings", async (c) => {
				c.check("legacy install exits 0", (await c.install(legacyExe)) === 0);
				const custom = join(c.dir, "custom store");
				const markerText = writeCustomMarker(c.inst, custom);
				const customBefore = await c.seed(custom);
				c.check("upgrade to fixed exits 0", (await c.install(fixedExe)) === 0);
				c.check("marker byte-identical after upgrade", readMarker(c.inst) === markerText, readMarker(c.inst));
				await c.expectUnchanged("custom store after upgrade", customBefore, custom);
			});

			await runScenario("legacy-to-fixed-locked", "PRESERVATION FAILURE: when state cannot be protected, setup stops before the unfixed uninstaller runs and changes nothing; it succeeds once the lock is gone", async (c) => {
				c.check("legacy install exits 0", (await c.install(legacyExe)) === 0);
				const before = await c.seed();
				const programBefore = await manifest(join(c.inst, "resources"));
				await c.lock(join(c.inst, "data", "worktrees", "w1"), join(c.inst, "data", "ao.db"));
				const code = await c.install(fixedExe);
				c.check("setup stops with exit 3", code === 3, code);
				await c.expectUnchanged("state after refused upgrade", before);
				c.check("no stash folder left", !existsSync(c.stash));
				const programAfter = await manifest(join(c.inst, "resources"));
				c.check("previous version still fully installed", existsSync(join(c.inst, exeName)) && JSON.stringify(programBefore) === JSON.stringify(programAfter));
				const reg = await c.registry();
				c.check("registry still describes the previous version", reg.install.length === 1 && reg.install[0].PreservesState === "", reg.install);
				await c.releaseLocks();
				c.check("upgrade after releasing the lock exits 0", (await c.install(fixedExe)) === 0);
				await c.expectUnchanged("state after the successful upgrade", before);
				c.check("stash folder removed", !existsSync(c.stash));
			});
		}
	} catch (err) {
		report.aborted = String(err?.stack ?? err);
		step(`ABORTED: ${err?.message}`);
	} finally {
		await releaseLocks();
		const hostAfter = await hostSnapshot();
		report.host.changes = hostChanges(hostBefore, hostAfter);
		report.host.after = hostAfter.installs.map((i) => ({ key: i.key, dir: i.dir, pids: i.pids.length }));
		report.registryLeft = [...hostAfter.uninstallKeys.filter((k) => k.DisplayName.startsWith(product)).map((k) => k.key), ...hostAfter.installKeys.filter((k) => under(k.InstallLocation, root)).map((k) => k.key)];
		if (existsSync(join(root, LAB_MARKER)) && readdirSync(root).length === 1) rmSync(root, { recursive: true, force: true });
		report.labRootRemoved = !existsSync(root);
		report.finishedAt = new Date().toISOString();
		report.passed = !report.aborted && report.scenarios.length > 0 && report.scenarios.every((s) => s.passed) && report.host.changes.length === 0 && report.registryLeft.length === 0;
		writeFileSync(join(out, `nsis-state-${crossVolume ? "cross-volume" : "same-volume"}.json`), JSON.stringify(report, null, 2));
	}
	return report;
}

if (process.argv[1]?.endsWith("nsis-state-harness.mjs")) {
	main().then((r) => {
		process.stdout.write(`${JSON.stringify({ passed: r.passed, aborted: r.aborted, crossVolume: r.crossVolume, scenarios: r.scenarios.map((s) => ({ name: s.name, passed: s.passed, failed: s.checks.filter((c) => !c.ok).map((c) => c.check) })), hostChanges: r.host.changes, registryLeft: r.registryLeft }, null, 2)}\n`);
		process.exit(r.passed ? 0 : 1);
	}).catch((e) => { process.stderr.write(`${e.stack}\n`); process.exit(1); });
}

// Shared with nsis-memories-harness.mjs.
export { exec, ps, psJson, sha256, manifest, under, lower, processes, installKeys, uninstallKeys, hostSnapshot, hostChanges, shortcuts };
