// The product this build belongs to, read from the single brand source.
// Shared by the scripts that stamp a name into something a person reads:
// the browser extension's pages and manifest, and the macOS helper's
// Info.plist. AO_BRAND=blueashai is the production build setting; unset is
// the legacy upstream profile.
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const frontend = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

export function productName(env = process.env) {
	const brands = JSON.parse(readFileSync(path.join(frontend, "src", "shared", "brands.json"), "utf8"));
	return (brands[env.AO_BRAND ?? ""] ?? brands.legacy).visibleName;
}
