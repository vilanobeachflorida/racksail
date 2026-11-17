/*
 * Where the module's screens are, which the screens and the command bar's
 * actions link to. The entry file doesn't need it, so it loads with them
 * rather than with the shell.
 */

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
