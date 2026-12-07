// The product name this extension belongs to. The bundle is built per brand
// (scripts/build-browser-extension.mjs defines __AO_PRODUCT_NAME__ from
// src/shared/brands.json), so the strings Chrome shows name the product that
// installed it. An unbranded build keeps upstream's name.
declare const __AO_PRODUCT_NAME__: string | undefined;

export const PRODUCT_NAME: string = typeof __AO_PRODUCT_NAME__ === "string" && __AO_PRODUCT_NAME__ ? __AO_PRODUCT_NAME__ : "Orchestrator";

/** The extension's own name, as Chrome lists it. */
export const BRIDGE_NAME = `${PRODUCT_NAME} Browser Bridge`;
