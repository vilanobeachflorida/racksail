-- Package updates waiting to be installed, as last listed.
CREATE TABLE monitoring_updates (
	name      TEXT NOT NULL PRIMARY KEY,
	installed TEXT NOT NULL,
	candidate TEXT NOT NULL,
	security  INTEGER NOT NULL,
	origin    TEXT NOT NULL,
	-- When it was first seen waiting, UTC with a fixed width.
	seen      TEXT NOT NULL
) STRICT, WITHOUT ROWID;

-- Known vulnerabilities in the runtimes sites use, as osv.dev last
-- answered.
CREATE TABLE monitoring_vulns (
	id        TEXT NOT NULL,
	-- The runtime it was found in, such as php/8.4.
	runtime   TEXT NOT NULL,
	package   TEXT NOT NULL,
	ecosystem TEXT NOT NULL,
	version   TEXT NOT NULL,
	summary   TEXT NOT NULL,
	severity  TEXT NOT NULL,
	aliases   TEXT NOT NULL,
	fixed     TEXT NOT NULL,
	seen      TEXT NOT NULL,
	PRIMARY KEY (id, runtime)
) STRICT, WITHOUT ROWID;

-- Early warnings, raised and cleared.
CREATE TABLE monitoring_warnings (
	id       TEXT NOT NULL PRIMARY KEY,
	kind     TEXT NOT NULL,
	target   TEXT NOT NULL,
	scope    TEXT NOT NULL,
	resource TEXT NOT NULL,
	severity TEXT NOT NULL,
	title    TEXT NOT NULL,
	message  TEXT NOT NULL,
	-- What the warning carries, such as a forecast, as JSON.
	data     TEXT NOT NULL,
	since    TEXT NOT NULL,
	updated  TEXT NOT NULL,
	-- When it cleared; empty while it holds.
	cleared  TEXT NOT NULL DEFAULT ''
) STRICT, WITHOUT ROWID;

CREATE INDEX monitoring_warnings_by_cleared ON monitoring_warnings (cleared);

-- Every time an alert fired, and when it resolved.
CREATE TABLE monitoring_alerts (
	id       INTEGER PRIMARY KEY,
	rule     TEXT NOT NULL,
	scope    TEXT NOT NULL,
	severity TEXT NOT NULL,
	fired    TEXT NOT NULL,
	resolved TEXT NOT NULL DEFAULT '',
	value    REAL,
	detail   TEXT NOT NULL
) STRICT;

CREATE INDEX monitoring_alerts_by_rule ON monitoring_alerts (rule, fired);
CREATE INDEX monitoring_alerts_by_fired ON monitoring_alerts (fired);
