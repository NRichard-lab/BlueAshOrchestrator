// Real Windows lifecycle test of the Memories store on an isolated, test-identity install.
//
//   node scripts/nsis-memories-harness.mjs --id <id> --installers <dir> --first 0.99.3 --second 0.99.4
//        --root <new empty lab dir, no spaces> --out <report dir>
//
// It checks that a Memories store survives the app: it is created where the user said during
// setup, stays byte-identical through an upgrade, an uninstall and an uninstall with
// --delete-app-data, is found and reopened by a reinstall, and is reported missing (never
// replaced by an empty one) when its folder is gone. It also checks search by meaning end to end:
// the installed app sets up its pinned search engine (a download of about 2 GB, so this needs an
// internet connection and Python 3.11 or newer), keeps the engine's database inside the chosen
// Memories folder, and answers by meaning before and after a restart, an upgrade and a reinstall.
// --skip-engine leaves that part out.
//
// What is REAL: the NSIS installers and uninstallers; the installer wizard, including its Memories
// page, driven through UI Automation; the installed daemon binary, started from the install folder
// and used through its HTTP API and its own `ao memory` CLI; the registry pointer it writes; the
// search engine that daemon downloads, installs and runs.
// What is test-scoped: the build identity (own exe name, appId, install key, product name, and
// therefore its own Memories pointer key and default folder). The desktop window is never opened:
// the daemon is the component that owns Memories.
//
// Safety: --root must be new or empty and outside every registered install; only installers named
// for the test identity run; the daemon it starts is the one inside --root and is the only process
// it ends; the pointer key it removes is the test product's; installed apps are snapshotted before
// and compared after every step.
import { spawn } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { exec, hostChanges, hostSnapshot, installKeys, lower, manifest, processes, ps, sha256, under, uninstallKeys } from "./nsis-state-harness.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const arg = (n) => { const i = process.argv.indexOf(`--${n}`); return i >= 0 ? process.argv[i + 1] : undefined; };
const step = (m) => process.stderr.write(`[memories ${new Date().toISOString()}] ${m}\n`);
const hash = (data) => createHash("sha256").update(data).digest("hex");

export async function main() {
	const id = arg("id");
	const installers = arg("installers") && resolve(arg("installers"));
	const first = arg("first");
	const second = arg("second");
	if (!id || !installers || !first || !second || !arg("root") || !arg("out")) throw new Error("usage: --id <id> --installers <dir> --first <version> --second <version> --root <new lab dir> --out <report dir>");
	if (process.platform !== "win32") throw new Error("this harness needs Windows");
	const root = resolve(arg("root"));
	const out = resolve(arg("out"));
	if (/\s/.test(root)) throw new Error(`--root must not contain whitespace: ${root}`);
	const product = `AO Update Test ${id}`;
	const setup = (v) => join(installers, `${product} Setup ${v}.exe`);
	for (const v of [first, second]) if (!existsSync(setup(v))) throw new Error(`missing installer ${setup(v)}`);
	const pointerKey = `Registry::HKEY_CURRENT_USER\\Software\\${product}\\Memories`;
	const readPointer = async () => {
		const r = await ps(`$p = Get-ItemProperty '${pointerKey}' -ErrorAction SilentlyContinue; if ($p) { [pscustomobject]@{ HomePath=[string]$p.HomePath; StoreId=[string]$p.StoreId; SetupChoice=[string]$p.SetupChoice } | ConvertTo-Json -Compress }`);
		return r.out.trim() ? JSON.parse(r.out) : null;
	};

	// ---- isolation preconditions (read-only)
	const hostBefore = await hostSnapshot();
	const hostKeysBefore = { uninstall: hostBefore.uninstallKeys, install: hostBefore.installKeys };
	for (const k of hostBefore.installKeys) {
		const dir = k.InstallLocation.replace(/[\\/]+$/, "");
		if (under(root, dir) || under(dir, root)) throw new Error(`--root ${root} overlaps the registered install ${dir}`);
	}
	if (hostBefore.uninstallKeys.some((k) => k.DisplayName.startsWith(product))) throw new Error(`a "${product}" install is already registered`);
	if (await readPointer()) throw new Error(`a Memories pointer for "${product}" already exists; remove ${pointerKey} first`);
	if (existsSync(root) && readdirSync(root).length > 0) throw new Error(`--root ${root} must be new or empty`);
	mkdirSync(root, { recursive: true });
	mkdirSync(out, { recursive: true });

	const inst = join(root, "inst", `ao-test-${id}`);
	const home = join(root, "My-Memories");
	const report = {
		startedAt: new Date().toISOString(), id, root, installDir: inst, memoriesHome: home, pointerKey,
		installers: Object.fromEntries(await Promise.all([first, second].map(async (v) => [v, { file: setup(v), sha256: await sha256(setup(v)), size: statSync(setup(v)).size }]))),
		commands: [], checks: [], host: { keysBefore: hostKeysBefore },
	};
	const check = (label, ok, detail) => { report.checks.push({ check: label, ok: Boolean(ok), ...(detail === undefined ? {} : { detail }) }); step(`${ok ? "ok  " : "FAIL"} ${label}${ok ? "" : ` ${JSON.stringify(detail ?? "").slice(0, 400)}`}`); };
	const record = (cmd, r) => { report.commands.push({ cmd, exit: r.code, ms: r.ms }); step(`   ${cmd} -> exit ${r.code} (${r.ms} ms)`); return r; };
	// While the test app is installed its own two registry keys exist. Those, and only those, are
	// left out of the comparison: an uninstall key with the test product's name whose uninstaller is
	// inside the lab, and an install key whose location is inside the lab. Every other key, of any
	// product, must be exactly as it was.
	const withoutTestKeys = (snapshot) => ({
		...snapshot,
		uninstallKeys: snapshot.uninstallKeys.filter((k) => !(k.DisplayName.startsWith(product) && lower(k.UninstallString).includes(lower(root)))),
		installKeys: snapshot.installKeys.filter((k) => !under(k.InstallLocation, root)),
	});
	const hostUntouched = async (when) => { const now = await hostSnapshot(); report.host[when] = { testKeysPresent: now.uninstallKeys.length - withoutTestKeys(now).uninstallKeys.length + now.installKeys.length - withoutTestKeys(now).installKeys.length }; const changes = hostChanges(hostBefore, withoutTestKeys(now)); check(`installed apps untouched ${when}`, changes.length === 0, changes); if (changes.length > 0) throw new Error(`an installed app changed ${when}: ${changes.join("; ")}`); };

	let daemon;
	let port;
	const base = () => `http://127.0.0.1:${port}`;
	const api = async (method, path, body) => {
		const r = await fetch(`${base()}/api/v1${path}`, { method, ...(body === undefined ? {} : { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }) });
		const text = await r.text();
		let json; try { json = text ? JSON.parse(text) : undefined; } catch { json = undefined; }
		return { status: r.status, json, text };
	};
	const daemonExe = () => join(inst, "resources", "daemon", "ao.exe");
	const daemonEnv = () => {
		const pin = JSON.parse(readFileSync(join(inst, "ao-instance.json"), "utf8"));
		port = pin.port;
		return { ...process.env, AO_DATA_DIR: join(inst, "data"), AO_RUN_FILE: resolve(inst, pin.runFile), AO_PORT: String(pin.port), AO_TELEMETRY_REMOTE: "off",
			AO_MEMORIES_DIR_NAME: product, AO_MEMORIES_RUNTIME_DIR: join(root, "runtime") };
	};
	/** Starts the daemon that the installer put in the install folder. */
	async function startDaemon() {
		if (!under(daemonExe(), root)) throw new Error("refusing to start a daemon outside the lab");
		const env = daemonEnv();
		daemon = spawn(daemonExe(), ["daemon"], { env, cwd: inst, stdio: ["ignore", "ignore", "ignore"] });
		const started = Date.now();
		for (;;) {
			await sleep(500);
			try { if ((await fetch(`${base()}/healthz`)).status === 200) break; } catch { /* not yet */ }
			if (daemon.exitCode !== null) throw new Error(`the installed daemon exited with ${daemon.exitCode}`);
			if (Date.now() - started > 90000) throw new Error("the installed daemon did not become healthy");
		}
		report.commands.push({ cmd: `"${daemonExe()}" daemon`, started: true, ms: Date.now() - started });
		step(`   started installed daemon pid ${daemon.pid} on port ${port}`);
	}
	async function stopDaemon() {
		if (!daemon) return;
		const d = daemon;
		daemon = undefined;
		try { await fetch(`${base()}/shutdown`, { method: "POST" }); } catch { /* already gone */ }
		for (let i = 0; i < 60 && d.exitCode === null; i++) await sleep(500);
		if (d.exitCode === null) d.kill();
		await sleep(1500);
	}
	const cli = async (...args) => record(`"${daemonExe()}" ${args.join(" ")}`, await exec(daemonExe(), args, { env: daemonEnv(), cwd: inst }));
	const uninstaller = () => {
		const found = readdirSync(inst).filter((f) => /^Uninstall .*\.exe$/i.test(f) && f.includes(`ao-test-${id}`));
		if (found.length !== 1 || !under(join(inst, found[0]), root)) throw new Error(`uninstaller not uniquely identified: ${JSON.stringify(found)}`);
		return join(inst, found[0]);
	};
	/** Uninstalls the way Windows starts an uninstaller: it copies itself to %TEMP% and the copy does the work. */
	async function uninstall(extra = []) {
		const r = record(`"${uninstaller()}" /S ${extra.join(" ")}`.trim(), await exec(uninstaller(), ["/S", ...extra]));
		const started = Date.now();
		await sleep(1500);
		while (Date.now() - started < 120000 && (await processes()).some((p) => lower(p.CommandLine).includes(lower(`_?=${inst}`)))) await sleep(1000);
		return r.code;
	}
	/** Every file the store keeps for the user, and its catalog, by hash. The index and the lock are not user content. */
	const homeManifest = async () => Object.fromEntries(Object.entries(await manifest(home)).filter(([k]) => !k.startsWith("hindsight") && k !== "datadir.lock" && !k.startsWith("logs")));
	const sameManifest = (a, b) => { const diff = []; for (const k of new Set([...Object.keys(a), ...Object.keys(b)])) if (a[k] !== b[k]) diff.push(`${k}: ${a[k] ?? "absent"} -> ${b[k] ?? "absent"}`); return diff; };

	// Source files of every awkward kind, outside the store.
	const sources = join(root, "outbox");
	const fixtures = {
		"report/index.html": Buffer.from('<!doctype html><link rel="stylesheet" href="assets/site.css"><p>report</p>'),
		"report/assets/site.css": Buffer.from("p{color:teal}"),
		"report/data.bin": randomBytes(2 * 1024 * 1024),
		"notes ümläut 日本語.md": Buffer.from("# Findings\nThe uninstaller keeps user data.\n"),
		"empty.bin": Buffer.alloc(0),
		"handbook/removal.md": Buffer.from("# Removal\nWhen the program is taken off the computer, everything a person saved stays exactly where it was.\n"),
		"handbook/kitchen.md": Buffer.from("# Kitchen\nSimmer the tomatoes with garlic and basil for twenty minutes, then season.\n"),
	};
	for (const [rel, data] of Object.entries(fixtures)) { mkdirSync(dirname(join(sources, rel)), { recursive: true }); writeFileSync(join(sources, rel), data); }
	const expected = { "report/index.html": hash(fixtures["report/index.html"]), "report/assets/site.css": hash(fixtures["report/assets/site.css"]), "report/data.bin": hash(fixtures["report/data.bin"]) };

	/** Reads every memory through the API and returns { "<title>/<relPath>": sha256 of the bytes served }. */
	async function servedContent() {
		const listed = await api("GET", "/memories");
		const served = {};
		for (const m of listed.json?.memories ?? []) {
			for (const a of m.attachments) {
				const r = await fetch(`${base()}/api/v1/memories/attachments/${a.id}/content`);
				served[`${m.title}/${a.relPath}`] = hash(Buffer.from(await r.arrayBuffer()));
			}
		}
		return served;
	}

	// ---- search by meaning
	const withEngine = !process.argv.includes("--skip-engine");
	const runtimeRoot = join(root, "runtime");
	const pgHome = join(home, "hindsight", "pg0");
	const profilePg0 = join(process.env.USERPROFILE, ".pg0");
	const profilePg0Before = existsSync(profilePg0) ? statSync(profilePg0).mtimeMs : null;
	const QUESTIONS = [["does uninstalling delete my files", "removal.md"], ["how long should the sauce cook", "kitchen.md"]];
	const find = (dir, name, depth = 6) => { if (depth < 0 || !existsSync(dir)) return []; return readdirSync(dir, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? find(join(dir, e.name), name, depth - 1) : e.name === name ? [join(dir, e.name)] : [])); };
	// What runs from the lab, or was started on a path inside it. This harness, the shells that
	// started it and anything else that merely names the lab in its arguments are not the lab's.
	const labProcesses = async () => {
		const all = await processes();
		const mine = new Set([process.pid]);
		for (let pid = process.ppid, hops = 0; pid && hops < 32 && !mine.has(pid); hops++) { mine.add(pid); pid = all.find((p) => p.ProcessId === pid)?.ParentProcessId; }
		return all.filter((p) => !mine.has(p.ProcessId) && !lower(p.CommandLine ?? "").includes("nsis-memories-harness")
			&& (under(p.ExecutablePath, root) || (/^(postgres|pg0|pg_ctl|python|hindsight)/i.test(p.Name) && lower(p.CommandLine ?? "").replaceAll("/", "\\").includes(lower(root)))));
	};
	async function waitEngine(ms) {
		const started = Date.now();
		let engine;
		for (;;) {
			engine = (await api("GET", "/memories/store")).json?.engine;
			if (engine?.state === "running" || engine?.state === "error" || Date.now() - started > ms) return { ...engine, waitedMs: Date.now() - started };
			await sleep(5000);
		}
	}
	/** Asks each question until the engine has indexed the library, and returns what came first. */
	async function byMeaning(ms = 300000) {
		const started = Date.now();
		for (;;) {
			const answers = [];
			for (const [query, want] of QUESTIONS) {
				const r = (await api("POST", "/memories/search", { query, limit: 5 })).json;
				answers.push({ query, want, available: r?.semanticAvailable === true, error: r?.semanticError, hits: (r?.semantic ?? []).map((h) => h.relPath), keywordHits: (r?.keyword ?? []).length });
			}
			if (answers.every((a) => a.hits[0]?.endsWith(a.want)) || Date.now() - started > ms) return answers;
			await sleep(5000);
		}
	}
	/** The engine is the one this app installed, it runs under the installed daemon, and its database is in the chosen folder. */
	async function engineChecks(when, waitMs) {
		if (!withEngine) return;
		const engine = await waitEngine(waitMs);
		check(`search engine running ${when}`, engine.state === "running", engine);
		const procs = await processes();
		const self = procs.find((p) => p.ProcessId === daemon.pid);
		check(`the daemon running it is the installed executable ${when}`, self && lower(self.ExecutablePath) === lower(daemonExe()), self?.ExecutablePath);
		const server = procs.filter((p) => under(p.ExecutablePath, runtimeRoot) && /hindsight/i.test(`${p.Name} ${p.CommandLine}`));
		check(`the engine process is the lab runtime's, started by that daemon ${when}`, server.some((p) => p.ParentProcessId === daemon.pid), server.map((p) => ({ exe: p.ExecutablePath, parent: p.ParentProcessId })));
		const postgres = procs.filter((p) => /^postgres/i.test(p.Name));
		const ours = postgres.filter((p) => lower(p.CommandLine ?? "").replaceAll("/", "\\").includes(lower(pgHome)));
		check(`PostgreSQL runs on the database inside the chosen Memories folder ${when}`, ours.length > 0, postgres.map((p) => ({ exe: p.ExecutablePath, cmd: (p.CommandLine ?? "").slice(0, 300) })));
		check(`the database is on disk under <Memories>\\hindsight\\pg0 ${when}`, find(pgHome, "PG_VERSION").length > 0, pgHome);
		check(`no database appeared in the user profile ${when}`, (existsSync(profilePg0) ? statSync(profilePg0).mtimeMs : null) === profilePg0Before, profilePg0);
		const answers = await byMeaning();
		for (const a of answers) check(`"${a.query}" finds ${a.want} by meaning ${when}`, a.available && a.hits[0]?.endsWith(a.want), a);
		report.engine[when] = { engine, answers, processes: (await labProcesses()).map((p) => ({ pid: p.ProcessId, parent: p.ParentProcessId, exe: p.ExecutablePath, cmd: (p.CommandLine ?? "").slice(0, 400) })) };
	}
	/** After the daemon stops, nothing of the lab may still run: an engine left behind would hold the folder open. */
	async function nothingRunning(when) {
		let left = await labProcesses();
		for (let i = 0; i < 20 && left.length > 0; i++) { await sleep(1000); left = await labProcesses(); }
		check(`no lab process is left running ${when}`, left.length === 0, left.map((p) => p.ExecutablePath));
	}
	report.engine = { tested: withEngine, runtimeRoot, pgHome };

	let storeId;
	try {
		// ================= 1. first install through the wizard, choosing the Memories folder
		step(`== first install of ${first} through the wizard`);
		const wizard = spawn(setup(first), [], { stdio: "ignore" });
		const transcript = join(out, "memories-wizard.json");
		const driver = record("nsis-fresh-install-driver.ps1", await exec("powershell", ["-NoProfile", "-ExecutionPolicy", "Bypass", "-File", join(here, "nsis-fresh-install-driver.ps1"),
			"-InstallerPid", String(wizard.pid), "-InstallerDir", installers, "-LabRoot", root, "-InstallDir", inst, "-MemoriesDir", home, "-Identity", id, "-OutFile", transcript]));
		const wizardLog = existsSync(transcript) ? JSON.parse(readFileSync(transcript, "utf8").replace(/^﻿/, "")) : { status: "no transcript", transcript: [] };
		report.wizard = wizardLog;
		check("wizard completed", driver.code === 0 && wizardLog.status === "finished", { exit: driver.code, status: wizardLog.status, last: wizardLog.transcript.slice(-2) });
		for (let i = 0; i < 30 && wizard.exitCode === null; i++) await sleep(500);
		const offered = wizardLog.transcript.find((e) => e.note === "memories page default")?.data ?? "";
		check("the Memories page offered %LOCALAPPDATA%\\<product>\\Memories", lower(offered) === lower(join(process.env.LOCALAPPDATA, product, "Memories")), offered);
		check("the Memories page said a new folder would be made", /A new, empty Memories folder will be made here/.test(wizardLog.transcript.find((e) => e.note === "memories page text after typing")?.data ?? ""));
		check("app installed in the lab", existsSync(join(inst, `ao-test-${id}.exe`)) && existsSync(daemonExe()));
		let pointer = await readPointer();
		check("setup recorded the chosen folder and nothing else", pointer?.SetupChoice === home && !pointer.HomePath, pointer);
		check("setup did not create the Memories folder", !existsSync(home));
		check("no app process was started by setup", !(await processes()).some((p) => under(p.ExecutablePath, inst)));
		await hostUntouched("after the wizard install");

		// ================= 2. first start: the store is created where the user said
		step("== first start of the installed daemon");
		await startDaemon();
		let status = (await api("GET", "/memories/store")).json;
		check("store is ready at the chosen folder", status?.state === "ready" && status.homePath === home, status);
		storeId = status?.storeId;
		pointer = await readPointer();
		check("pointer names the folder and store; setup choice forgotten", pointer?.HomePath === home && pointer.StoreId === storeId && !pointer.SetupChoice, pointer);
		check("store marker and catalog exist", existsSync(join(home, "blueash-memories.json")) && existsSync(join(home, "catalog", "memories.db")));

		const created = await api("POST", "/memories", { scopeKind: "project", scopeId: "demo", title: "Site review", origin: "agent", sessionId: "sess-1", paths: [join(sources, "report")] });
		check("memory created from a folder", created.status === 201 && created.json?.attachments?.length === 3, created.text.slice(0, 300));
		const added = await cli("memory", "add", join(sources, "notes ümläut 日本語.md"), join(sources, "empty.bin"), "--title", "Notes");
		check("`ao memory add` from the installed CLI exits 0", added.code === 0, added.out.slice(0, 300));
		const handbook = await api("POST", "/memories", { scopeKind: "user", scopeId: "me", title: "Handbook", paths: [join(sources, "handbook")] });
		check("a second memory created from a folder", handbook.status === 201 && handbook.json?.attachments?.length === 2, handbook.text.slice(0, 300));
		const noteId = (await api("GET", "/memories")).json.memories.find((m) => m.title === "Notes").attachments.find((a) => a.relPath.endsWith(".md"));
		const edit = await fetch(`${base()}/api/v1/memories/attachments/${noteId.id}/content`, { method: "PUT", headers: { "If-Match": `"${noteId.sha256}"` }, body: "# Findings\nEdited once.\n" });
		check("edit recorded as a second version", edit.status === 200 && (await edit.json()).versionCount === 2);
		const before = await servedContent();
		check("stored bytes equal the source files", Object.entries(expected).every(([rel, sum]) => before[`Site review/${rel}`] === sum), before);
		check("all 7 files are served", Object.keys(before).length === 7, Object.keys(before));
		// The note was just edited, so search for a word only the new text has.
		const search = await cli("memory", "search", "Edited");
		check("`ao memory search` finds text by words", search.code === 0 && search.out.includes("Notes / notes"), search.out.slice(0, 300));

		if (withEngine) {
			// ================= 2b. the installed app sets up its search engine
			step("== search engine: set up by the installed app (downloads about 2 GB)");
			const off = await byMeaning(0);
			check("before setup, search by meaning is reported as off and words still work", off.every((a) => !a.available && a.hits.length === 0), off);
			const engineBefore = (await api("GET", "/memories/store")).json?.engine;
			check("before setup the engine is reported as not installed", engineBefore?.state === "not_installed" && under(engineBefore.runtimeDir, runtimeRoot), engineBefore);
			const setupRun = await cli("memory", "engine", "setup");
			check("`ao memory engine setup` from the installed CLI exits 0", setupRun.code === 0, setupRun.out.slice(0, 300));
			await engineChecks("after setup", 45 * 60 * 1000);
			const runtimeDir = (await api("GET", "/memories/store")).json?.engine?.runtimeDir ?? "";
			const packages = join(runtimeDir, "venv", "Lib", "site-packages");
			const pinned = existsSync(packages) ? readdirSync(packages).filter((n) => /^(hindsight[_-]api[_-]slim|flashrank)-.*\.dist-info$/i.test(n)) : [];
			report.engine.packages = pinned;
			report.engine.installed = existsSync(join(runtimeDir, "installed.json")) ? JSON.parse(readFileSync(join(runtimeDir, "installed.json"), "utf8")) : (existsSync(runtimeDir) ? readdirSync(runtimeDir) : null);
			check("the runtime was installed in the lab, at the pinned versions", under(runtimeDir, runtimeRoot) && pinned.some((n) => /slim-1\.3\.1\.dist-info$/i.test(n)) && pinned.some((n) => /^flashrank-0\.2\.10\.dist-info$/i.test(n)), { runtimeDir, pinned });
			const told = await cli("memory", "search", ...QUESTIONS[0][0].split(" "));
			check("`ao memory search` answers by meaning", told.code === 0 && /By meaning:\s+Handbook \/ handbook\/removal\.md/.test(told.out), told.out.slice(0, 400));
			const shownEngine = await cli("memory", "engine", "status");
			check("`ao memory engine status` shows it running and where it is installed", shownEngine.code === 0 && /Search engine: running/.test(shownEngine.out) && shownEngine.out.includes(runtimeDir), shownEngine.out.slice(0, 300));

			step("== search engine: restart of the installed daemon");
			await stopDaemon();
			await nothingRunning("after the daemon stopped");
			await startDaemon();
			await engineChecks("after a restart", 10 * 60 * 1000);

			// The server dies on its own. The app has to notice, shut its database
			// down, say so, and start it again when asked.
			step("== search engine: the server is killed");
			const server = (await processes()).find((p) => under(p.ExecutablePath, runtimeRoot) && /hindsight/i.test(`${p.Name} ${p.CommandLine}`) && p.ParentProcessId === daemon.pid);
			check("the engine's server process was found", Boolean(server), server?.ExecutablePath);
			if (server) {
				record(`taskkill /PID ${server.ProcessId} /T /F`, await exec("taskkill", ["/PID", String(server.ProcessId), "/T", "/F"]));
				let noticed;
				for (let i = 0; i < 60; i++) {
					noticed = (await api("GET", "/memories/store")).json?.engine;
					if (noticed?.state === "error") break;
					await sleep(1000);
				}
				check("the app reports the engine as failed, with where to look", noticed?.state === "error" && /hindsight\.log/.test(noticed.error ?? ""), noticed);
				let database = [];
				for (let i = 0; i < 90; i++) {
					database = (await processes()).filter((p) => /^postgres/i.test(p.Name) && lower(p.CommandLine ?? "").replaceAll("/", "\\").includes(lower(pgHome)));
					if (database.length === 0) break;
					await sleep(1000);
				}
				check("the database was shut down after its server died", database.length === 0, database.map((p) => p.ProcessId));
				const words = await cli("memory", "search", "Edited");
				check("search by words still works without the engine", words.code === 0 && words.out.includes("Notes / notes"), words.out.slice(0, 300));
				const again = await cli("memory", "engine", "start");
				check("`ao memory engine start` exits 0 after the failure", again.code === 0, again.out.slice(0, 300));
				await engineChecks("after it died and was started again", 10 * 60 * 1000);
			}
		}
		await stopDaemon();
		await nothingRunning("before the upgrade");
		const stored = await homeManifest();
		check("store holds files and versions on disk", Object.keys(stored).some((k) => k.startsWith("library/")) && Object.keys(stored).some((k) => k.startsWith("versions/blobs/")), Object.keys(stored).length);

		// ================= 3. upgrade
		step(`== upgrade to ${second} (--updated /S)`);
		const up = record(`"${setup(second)}" --updated /S`, await exec(setup(second), ["--updated", "/S"]));
		check("upgrade exits 0", up.code === 0, up.code);
		check("Memories folder byte-identical after the upgrade", sameManifest(stored, await homeManifest()).length === 0, sameManifest(stored, await homeManifest()).slice(0, 8));
		pointer = await readPointer();
		check("pointer unchanged by the upgrade", pointer?.HomePath === home && pointer.StoreId === storeId && !pointer.SetupChoice, pointer);
		await startDaemon();
		status = (await api("GET", "/memories/store")).json;
		check("upgraded app opens the same store", status?.state === "ready" && status.storeId === storeId && status.homePath === home, status);
		check("every memory serves the same bytes after the upgrade", JSON.stringify(await servedContent()) === JSON.stringify(before));
		const versions = (await api("GET", `/memories/attachments/${noteId.id}/versions`)).json?.versions ?? [];
		check("version history kept through the upgrade", versions.length === 2, versions.length);
		await engineChecks("after the upgrade", 10 * 60 * 1000);
		await stopDaemon();
		const afterUpgrade = await homeManifest();
		await hostUntouched("after the upgrade");

		// ================= 4. uninstall, twice over
		step("== uninstall");
		check("uninstall exits 0", (await uninstall()) === 0);
		check("program removed", !existsSync(join(inst, `ao-test-${id}.exe`)));
		check("Memories folder byte-identical after uninstall", sameManifest(afterUpgrade, await homeManifest()).length === 0, sameManifest(afterUpgrade, await homeManifest()).slice(0, 8));
		pointer = await readPointer();
		check("pointer survives uninstall", pointer?.HomePath === home && pointer.StoreId === storeId, pointer);
		check("uninstall removed its own registry keys", !(await uninstallKeys()).some((k) => k.DisplayName.startsWith(product)) && !(await installKeys()).some((k) => under(k.InstallLocation, root)));

		step(`== reinstall ${second} silently, then uninstall with --delete-app-data`);
		const re1 = record(`"${setup(second)}" /S /D=${inst}`, await exec(setup(second), ["/S", `/D=${inst}`]));
		check("silent reinstall exits 0", re1.code === 0, re1.code);
		pointer = await readPointer();
		check("silent install did not touch the pointer", pointer?.HomePath === home && pointer.StoreId === storeId && !pointer.SetupChoice, pointer);
		check("uninstall --delete-app-data exits 0", (await uninstall(["--delete-app-data"])) === 0);
		check("Memories folder byte-identical after uninstall --delete-app-data", sameManifest(afterUpgrade, await homeManifest()).length === 0, sameManifest(afterUpgrade, await homeManifest()).slice(0, 8));
		check("pointer survives uninstall --delete-app-data", (await readPointer())?.HomePath === home);
		await hostUntouched("after the uninstalls");

		// ================= 5. reinstall finds and reopens the store
		step(`== reinstall ${second} and reopen`);
		const re2 = record(`"${setup(second)}" /S /D=${inst}`, await exec(setup(second), ["/S", `/D=${inst}`]));
		check("reinstall exits 0", re2.code === 0, re2.code);
		await startDaemon();
		status = (await api("GET", "/memories/store")).json;
		check("reinstalled app reopens the same store without being told where it is", status?.state === "ready" && status.storeId === storeId && status.homePath === home && status.stats?.memories === 3, status);
		check("every memory serves the same bytes after reinstall", JSON.stringify(await servedContent()) === JSON.stringify(before));
		const shown = await cli("memory", "store", "status");
		check("`ao memory store status` shows the exact folder", shown.code === 0 && shown.out.includes(`Folder: ${home}`), shown.out.slice(0, 300));
		await engineChecks("after uninstall and reinstall", 10 * 60 * 1000);
		await stopDaemon();

		// ================= 6. the folder goes missing: reported, never replaced
		step("== Memories folder goes missing");
		const parked = `${home}-unplugged`;
		renameSync(home, parked);
		await startDaemon();
		status = (await api("GET", "/memories/store")).json;
		check("a missing folder is reported as missing", status?.state === "missing" && status.homePath === home && /not there/.test(status.reason ?? ""), status);
		const refused = await api("POST", "/memories", { scopeKind: "user", scopeId: "me", title: "x", paths: [join(sources, "empty.bin")] });
		check("writes fail with MEMORIES_UNAVAILABLE", refused.status === 503 && refused.json?.code === "MEMORIES_UNAVAILABLE", refused.text.slice(0, 200));
		const listRefused = await cli("memory", "ls");
		check("`ao memory ls` exits non-zero and says why", listRefused.code === 1 && /not there/.test(listRefused.out), listRefused.out.slice(0, 300));
		check("no empty store was created in its place", !existsSync(home));
		if (withEngine) check("the search engine does not start without its folder", (await api("GET", "/memories/store")).json?.engine?.state !== "running" && !(await processes()).some((p) => /^postgres/i.test(p.Name) && lower(p.CommandLine ?? "").includes(lower(root))));
		check("pointer still names the missing folder", (await readPointer())?.HomePath === home && (await readPointer())?.StoreId === storeId);
		await stopDaemon();
		await nothingRunning("before the folder returns");
		renameSync(parked, home);
		await startDaemon();
		status = (await api("GET", "/memories/store")).json;
		check("service returns when the folder is back", status?.state === "ready" && status.storeId === storeId && status.stats?.memories === 3, status);
		check("content intact after the round trip", JSON.stringify(await servedContent()) === JSON.stringify(before));

		// ================= 6b. the user moves the folder by hand and points the app at it
		// The app has no move of its own. This is the supported way to relocate a store.
		step("== the folder is moved by hand, then located");
		await stopDaemon();
		await nothingRunning("before the folder is moved by hand");
		const elsewhere = join(root, "Moved-By-Hand");
		renameSync(home, elsewhere);
		await startDaemon();
		status = (await api("GET", "/memories/store")).json;
		check("the moved folder is reported missing, not replaced", status?.state === "missing" && !existsSync(home), status);
		const noMove = await api("POST", "/memories/store/move", { path: join(root, "App-Move") });
		check("the app offers no move of its own", noMove.status === 404 && !existsSync(join(root, "App-Move")), noMove.status);
		const located = await cli("memory", "store", "locate", elsewhere);
		check("`ao memory store locate` exits 0", located.code === 0, located.out.slice(0, 300));
		status = (await api("GET", "/memories/store")).json;
		check("the located folder is the same store, ready", status?.state === "ready" && status.storeId === storeId && lower(status.homePath) === lower(elsewhere) && status.stats?.memories === 3, status);
		pointer = await readPointer();
		check("the pointer names the located folder", lower(pointer?.HomePath ?? "") === lower(elsewhere) && pointer.StoreId === storeId, pointer);
		check("every memory serves the same bytes from the located folder", JSON.stringify(await servedContent()) === JSON.stringify(before));
		check("nothing was created where the folder used to be", !existsSync(home));
		if (withEngine) {
			const pgElsewhere = join(elsewhere, "hindsight", "pg0");
			const engine = await waitEngine(10 * 60 * 1000);
			const moved = (await processes()).filter((p) => /^postgres/i.test(p.Name) && lower(p.CommandLine ?? "").replaceAll("/", "\\").includes(lower(pgElsewhere)));
			check("the search engine runs on the database in the located folder", engine.state === "running" && moved.length > 0, { engine, postgres: moved.length });
			const answers = await byMeaning();
			for (const a of answers) check(`"${a.query}" finds ${a.want} by meaning from the located folder`, a.available && a.hits[0]?.endsWith(a.want), a);
		}
		// Back where the rest of the run expects it, the same way.
		await stopDaemon();
		await nothingRunning("before the folder is moved back");
		renameSync(elsewhere, home);
		await startDaemon();
		const back = await cli("memory", "store", "locate", home);
		status = (await api("GET", "/memories/store")).json;
		check("located again at its first place", back.code === 0 && status?.state === "ready" && status.storeId === storeId && lower(status.homePath) === lower(home), status);

		// ================= 7. files an earlier version kept are copied in at the next start, source untouched
		step("== files kept by an earlier version, on disposable data");
		await stopDaemon();
		await nothingRunning("before the earlier files are placed");
		const legacy = join(inst, "data", "artifacts", "old-session-1");
		mkdirSync(join(legacy, "charts"), { recursive: true });
		writeFileSync(join(legacy, "summary.md"), "# Old deliverable\n");
		writeFileSync(join(legacy, "charts", "q3.svg"), "<svg/>");
		const legacyBefore = await manifest(join(inst, "data", "artifacts"));
		await startDaemon();
		const afterImport = await servedContent();
		check("the app copied them into the store at start, without being asked", Object.keys(afterImport).length === Object.keys(before).length + 2, Object.keys(afterImport));
		check("the copy left its source byte-identical", JSON.stringify(legacyBefore) === JSON.stringify(await manifest(join(inst, "data", "artifacts"))));
		const again = (await api("POST", "/memories/import")).json;
		check("asking again copies nothing", again?.status === "complete" && again.filesImported === 0 && again.filesAlreadyImported === 2 && again.failures.length === 0, again);
		check("imported files serve their original bytes", Object.entries(afterImport).some(([k, v]) => k.endsWith("/summary.md") && v === hash("# Old deliverable\n")) && Object.entries(afterImport).some(([k, v]) => k.endsWith("/charts/q3.svg") && v === hash("<svg/>")), Object.keys(afterImport));
		await stopDaemon();
		await nothingRunning("at the end");
		await hostUntouched("after the reinstall and import");
		report.passedBeforeCleanup = report.checks.every((c) => c.ok);
	} catch (err) {
		report.error = String(err?.stack ?? err);
		step(`FAILED: ${err?.message}`);
	} finally {
		// ---- cleanup: only what this run made
		await stopDaemon();
		const cleanup = {};
		try {
			if (existsSync(inst) && readdirSync(inst).some((f) => /^Uninstall .*\.exe$/i.test(f))) cleanup.uninstallExit = await uninstall();
		} catch (e) { cleanup.uninstallError = String(e.message); }
		for (const k of (await uninstallKeys()).filter((x) => x.DisplayName.startsWith(product) && lower(x.UninstallString).includes(lower(root)))) {
			await ps(`$u='Registry::HKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\${k.key}'; if (@(Get-ChildItem $u).Count -eq 0) { Remove-Item $u }`);
		}
		for (const k of (await installKeys()).filter((x) => x.hive === "HKCU" && under(x.InstallLocation, root))) {
			await ps(`$s='Registry::HKEY_CURRENT_USER\\Software\\${k.key}'; if (@(Get-ChildItem $s).Count -eq 0) { Remove-Item $s }`);
		}
		// The pointer is the test product's own key, and only when it points into the lab.
		const pointer = await readPointer();
		if (pointer && (!pointer.HomePath || under(pointer.HomePath, root)) && (!pointer.SetupChoice || under(pointer.SetupChoice, root))) {
			const r = await ps(`$k='${pointerKey}'; $p='Registry::HKEY_CURRENT_USER\\Software\\${product}'; if (@(Get-ChildItem $k).Count -eq 0) { Remove-Item $k }; if ((Test-Path $p) -and @(Get-ChildItem $p).Count -eq 0 -and @((Get-Item $p).Property).Count -eq 0) { Remove-Item $p }; 'removed'`);
			cleanup.pointerKey = r.out.trim();
		} else if (pointer) cleanup.pointerKey = "left: it does not point into the lab";
		cleanup.pointerLeft = await readPointer();
		cleanup.registryLeft = [...(await uninstallKeys()).filter((x) => x.DisplayName.startsWith(product)).map((x) => x.key), ...(await installKeys()).filter((x) => under(x.InstallLocation, root)).map((x) => x.key)];
		// A failed run can leave the lab's own engine running. Only processes that run from the lab, or
		// were started on a path inside it, are ended; the lab root is unique to this run.
		const strays = await labProcesses();
		if (strays.length > 0) {
			cleanup.straysEnded = strays.map((p) => ({ pid: p.ProcessId, exe: p.ExecutablePath }));
			for (const p of strays) await ps(`Stop-Process -Id ${p.ProcessId} -Force -ErrorAction SilentlyContinue`);
			await sleep(3000);
		}
		cleanup.processesLeft = (await labProcesses()).map((p) => p.ExecutablePath);
		cleanup.profilePg0Changed = (existsSync(profilePg0) ? statSync(profilePg0).mtimeMs : null) !== profilePg0Before;
		// The disposable store is deleted by hand here, as a user would: nothing in the app does it.
		try { rmSync(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 500 }); } catch (e) { cleanup.rmError = String(e.message); }
		cleanup.labRootRemoved = !existsSync(root);
		cleanup.defaultHomeCreated = existsSync(join(process.env.LOCALAPPDATA, product));
		report.cleanup = cleanup;
		const hostAfter = await hostSnapshot();
		// After cleanup nothing is excluded: the registry must be exactly what it was before the run.
		report.host.changes = hostChanges(hostBefore, hostAfter);
		report.host.keysAfter = { uninstall: hostAfter.uninstallKeys, install: hostAfter.installKeys };
		report.host.installs = hostAfter.installs.map((i) => ({ key: i.key, dir: i.dir, pids: i.pids.length }));
		report.finishedAt = new Date().toISOString();
		report.passed = !report.error && report.checks.length > 0 && report.checks.every((c) => c.ok) && report.host.changes.length === 0
			&& cleanup.registryLeft.length === 0 && cleanup.pointerLeft === null && cleanup.processesLeft.length === 0 && cleanup.labRootRemoved && !cleanup.defaultHomeCreated && !cleanup.profilePg0Changed && !cleanup.straysEnded;
		writeFileSync(join(out, "nsis-memories.json"), JSON.stringify(report, null, 2));
	}
	return report;
}

if (process.argv[1]?.endsWith("nsis-memories-harness.mjs")) {
	main().then((r) => {
		process.stdout.write(`${JSON.stringify({ passed: r.passed, error: r.error, checks: `${r.checks.filter((c) => c.ok).length}/${r.checks.length}`, failed: r.checks.filter((c) => !c.ok).map((c) => c.check), hostChanges: r.host.changes, cleanup: r.cleanup }, null, 2)}\n`);
		process.exit(r.passed ? 0 : 1);
	}).catch((e) => { process.stderr.write(`${e.stack}\n`); process.exit(1); });
}
