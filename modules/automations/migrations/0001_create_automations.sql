-- Every run of a workflow, with its steps, their logs and what they gave,
-- as JSON in doc. A run waiting for a time, an approval or its turn says
-- when to look at it again in wake.
CREATE TABLE automations_runs (
	id       TEXT NOT NULL PRIMARY KEY,
	workflow TEXT NOT NULL,
	state    TEXT NOT NULL,
	-- Times are UTC with a fixed width, so they sort as text.
	queued   TEXT NOT NULL,
	wake     TEXT NOT NULL DEFAULT '',
	doc      TEXT NOT NULL
) STRICT;

CREATE INDEX automations_runs_by_workflow ON automations_runs (workflow, queued);
CREATE INDEX automations_runs_by_state ON automations_runs (state, wake);
CREATE INDEX automations_runs_by_queued ON automations_runs (queued);

-- Where the module keeps its place: the last event it looked at, and when
-- each schedule last fired.
CREATE TABLE automations_marks (
	key   TEXT NOT NULL PRIMARY KEY,
	value TEXT NOT NULL
) STRICT;
