// Builds the AO Browser Bridge Chrome extension (unpacked) into
// frontend/browser-extension/. The daemon ships it beside its binary and
// `ao browser chrome setup` installs it under the AO data directory.
import { copyFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { build } from "vite";

const frontend = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

// The product this bundle belongs to. Chrome shows the extension's name, its
// toolbar tooltip and its tab groups, so they name the product that installed
// it rather than the one this source was written for.
function productName() {
	const brands = JSON.parse(readFileSync(path.join(frontend, "src", "shared", "brands.json"), "utf8"));
	const brand = brands[process.env.AO_BRAND ?? ""] ?? brands.legacy;
	return brand.visibleName;
}
const source = path.join(frontend, "src", "browser-extension");
export const outDir = path.join(frontend, "browser-extension");

// Each script is a self-contained classic script: the service worker,
// the on-demand content script, and the three extension pages.
export const entries = [
	["background", "background.ts"],
	["content", "content.ts"],
	["consent", "pages/consent.ts"],
	["popup", "pages/popup.ts"],
	["options", "pages/options.ts"],
];

export async function buildBrowserExtension() {
	const product = productName();
	rmSync(outDir, { recursive: true, force: true });
	mkdirSync(outDir, { recursive: true });
	for (const [name, entry] of entries) {
		await build({
			configFile: false,
			logLevel: "warn",
			publicDir: false,
			define: { __AO_PRODUCT_NAME__: JSON.stringify(product) },
			build: {
				outDir,
				emptyOutDir: false,
				minify: false,
				sourcemap: false,
				target: "chrome120",
				lib: { entry: path.join(source, entry), formats: ["iife"], name: `aoBridge_${name}`, fileName: () => `${name}.js` },
			},
		});
	}
	for (const file of ["consent.html", "popup.html", "options.html", "pages.css"]) {
		copyFileSync(path.join(source, "pages", file), path.join(outDir, file));
	}
	for (const size of [16, 32, 48, 128]) {
		copyFileSync(path.join(source, "icons", `icon-${size}.png`), path.join(outDir, `icon-${size}.png`));
	}
	const manifest = JSON.parse(readFileSync(path.join(source, "manifest.json"), "utf8"));
	// The manifest is written per brand for the same reason as the strings above:
	// Chrome lists this extension under the product that installed it.
	const named = (value) => value.replaceAll("Orchestrator", product);
	manifest.name = named(manifest.name);
	manifest.description = named(manifest.description);
	if (manifest.action?.default_title) manifest.action.default_title = named(manifest.action.default_title);
	writeFileSync(path.join(outDir, "manifest.json"), `${JSON.stringify(manifest, null, "\t")}\n`);
	return outDir;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
	const dir = await buildBrowserExtension();
	console.log(`AO Browser Bridge built in ${path.relative(process.cwd(), dir) || dir}`);
}
