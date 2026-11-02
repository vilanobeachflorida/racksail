-- Every backup a policy ran: when, how it went, and what it did at each
-- destination and for each account, as JSON in detail.
CREATE TABLE backups_runs (
	id        TEXT NOT NULL PRIMARY KEY,
	policy    TEXT NOT NULL,
	frequency TEXT NOT NULL,
	manual    INTEGER NOT NULL DEFAULT 0,
	job       TEXT NOT NULL DEFAULT '',
	-- Times are UTC with a fixed width, so they sort as text.
	started   TEXT NOT NULL,
	finished  TEXT NOT NULL DEFAULT '',
	outcome   TEXT NOT NULL,
	added     INTEGER NOT NULL DEFAULT 0,
	processed INTEGER NOT NULL DEFAULT 0,
	message   TEXT NOT NULL DEFAULT '',
	detail    TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX backups_runs_by_policy ON backups_runs (policy, started);
CREATE INDEX backups_runs_by_started ON backups_runs (started);

-- Restore points: backups at destinations, scheduled snapshots and
-- snapshots taken before something risky, each with the account or the
-- server whose data it holds, and in detail which resources and paths.
CREATE TABLE backups_points (
	id          TEXT NOT NULL PRIMARY KEY,
	source      TEXT NOT NULL,
	time        TEXT NOT NULL,
	scope_level TEXT NOT NULL,
	scope_id    TEXT NOT NULL DEFAULT '',
	origin      TEXT NOT NULL DEFAULT '',
	destination TEXT NOT NULL DEFAULT '',
	run         TEXT NOT NULL DEFAULT '',
	snapshot    TEXT NOT NULL DEFAULT '',
	size        INTEGER NOT NULL DEFAULT 0,
	expires     TEXT NOT NULL DEFAULT '',
	reason      TEXT NOT NULL DEFAULT '',
	detail      TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX backups_points_by_scope ON backups_points (scope_level, scope_id, time);
CREATE INDEX backups_points_by_destination ON backups_points (destination, time);
CREATE INDEX backups_points_by_time ON backups_points (time);
CREATE INDEX backups_points_by_expiry ON backups_points (expires) WHERE expires != '';

-- Integrity checks and restore tests of destinations.
CREATE TABLE backups_tests (
	id          TEXT NOT NULL PRIMARY KEY,
	destination TEXT NOT NULL,
	kind        TEXT NOT NULL,
	started     TEXT NOT NULL,
	finished    TEXT NOT NULL DEFAULT '',
	passed      INTEGER NOT NULL DEFAULT 0,
	point       TEXT NOT NULL DEFAULT '',
	files       INTEGER NOT NULL DEFAULT 0,
	bytes       INTEGER NOT NULL DEFAULT 0,
	message     TEXT NOT NULL DEFAULT '',
	job         TEXT NOT NULL DEFAULT '',
	manual      INTEGER NOT NULL DEFAULT 0,
	detail      TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX backups_tests_by_destination ON backups_tests (destination, started);
CREATE INDEX backups_tests_by_started ON backups_tests (started);
