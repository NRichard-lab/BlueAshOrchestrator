// Types for the parts of the extension build that tests import, following
// update-origin-core.d.mts. The build itself stays plain JavaScript so Forge
// and npm scripts can run it without a compile step.

/**
 * Rewrites the product name in text the extension shows a person, the way
 * brand-text.ts does for the app's own strings: the word inside a longer
 * identifier and upstream's own "Orchestrator Cloud" are left alone, and the
 * article is fixed so "an Orchestrator" becomes "a <product>". An upstream
 * build (`product === "Orchestrator"`) is returned unchanged.
 */
export function productNamed(value: string, product: string): string;

/** Builds the unpacked extension into `outDir`, branded for this build. */
export function buildBrowserExtension(): Promise<string>;

/** Where the unpacked extension is written. */
export const outDir: string;

/** Each self-contained script the extension loads, as [name, entry] pairs. */
export const entries: Array<[string, string]>;
