// Types for the part of the macOS helper build that tests import, following
// update-origin-core.d.mts.

/**
 * Rewrites only the Info.plist keys macOS shows a person (the bundle's name and
 * the two usage descriptions) to this build's product name. The bundle
 * identifier and the executable's name are deliberately untouched: one is the
 * identity macOS remembers granted permissions against, the other is a path
 * component the app resolves.
 */
export function brandedPlist(plist: string, product: string): string;

/** Where the built helper's executable lives, inside its app bundle. */
export const DICTATION_HELPER_EXECUTABLE: string;

/** Builds and ad-hoc signs the helper bundle. macOS only. */
export function buildDictationHelper(options?: { arch?: string }): void;
