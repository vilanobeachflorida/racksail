import { lazy } from "react";

// What the forms of a stack's compose file show once the panel has read
// the file, and the warnings it asks to accept. They load as a form asks
// the panel to read the file, or when the browser is first idle, rather
// than with the form and its editor.
const fields = () => import("./stack-fields");
const checks = () => import("./checks");

export const ComposeSummaryView = lazy(() =>
  fields().then((f) => ({ default: f.ComposeSummaryView })),
);
export const WebFields = lazy(() => fields().then((f) => ({ default: f.WebFields })));
export const OpeningFields = lazy(() => fields().then((f) => ({ default: f.OpeningFields })));
export const RiskWarnings = lazy(() => checks().then((c) => ({ default: c.RiskWarnings })));

/** Loads them ahead of the panel's answer; showing one tries again if this fails. */
export function preloadReadParts() {
  fields().catch(() => {});
  checks().catch(() => {});
}
