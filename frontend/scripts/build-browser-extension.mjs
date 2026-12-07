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

// Rewrites the product name the way brand-text.ts does for the app's own
// strings: not inside a longer identifier, never "Orchestrator Cloud"
// (upstream's service), and "an Orchestrator" becomes "a <product>". An
// upstream build is returned unchanged, so its own wording keeps its article.
export function productNamed(value, product) {
	if (product === "Orchestrator") return value;
	return value.replace(
		/(?<![A-Za-z0-9_])([Aa]n )?Orchestrator(?![A-Za-z0-9_])(?![ -]Cloud)/g,
		(_match, article) => (article ? `${article[0] === "A" ? "A" : "a"} ` : "") + product,
	);
}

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
	const named = (value) => productNamed(value, product);
	for (const file of ["consent.html", "popup.html", "options.html", "pages.css"]) {
		const from = path.join(source, "pages", file);
		const to = path.join(outDir, file);
		// The pages a person actually reads — the consent dialog above all — name
		// the product, so they are rewritten on the way out like the manifest.
		// pages.css carries no prose, so it is copied as it is.
		if (file.endsWith(".html")) writeFileSync(to, named(readFileSync(from, "utf8")));
		else copyFileSync(from, to);
	}
	for (const size of [16, 32, 48, 128]) {
		copyFileSync(path.join(source, "icons", `icon-${size}.png`), path.join(outDir, `icon-${size}.png`));
	}
	const manifest = JSON.parse(readFileSync(path.join(source, "manifest.json"), "utf8"));
	// The manifest is written per brand for the same reason as the strings above:
	// Chrome lists this extension under the product that installed it.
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
