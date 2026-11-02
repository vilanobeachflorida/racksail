-- What the module's jobs found about a resource, such as when a
-- destination was last backed up to or how a restore went, as JSON. Only
-- the resource's reconciler copies them into its status, so a reconcile
-- never takes back what a job found while it ran.
CREATE TABLE backups_facts (
	resource TEXT NOT NULL PRIMARY KEY,
	facts    TEXT NOT NULL DEFAULT '{}',
	updated  TEXT NOT NULL
) STRICT;
