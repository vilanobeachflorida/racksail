/*
 * What the module's entry file needs, kept apart from the screens' code so
 * the entry, which loads with the shell, stays small.
 */

/** The module's kinds, by what they are. */
export const kindNames = {
  workflow: "automations.workflow",
} as const;

const base = "/automations";

/** Where the module's screens are. */
export const paths = {
  workflows: base,
  newWorkflow: `${base}/new`,
  importWorkflow: `${base}/import`,
  runs: `${base}/runs`,
  workflow: (id: string) => `${base}/${encodeURIComponent(id)}`,
  editWorkflow: (id: string) => `${base}/${encodeURIComponent(id)}/edit`,
  run: (workflow: string, run: string) =>
    `${base}/${encodeURIComponent(workflow)}/runs/${encodeURIComponent(run)}`,
} as const;
