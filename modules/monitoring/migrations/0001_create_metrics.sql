-- Every series of a metric the module records: a metric about one target,
-- with labels that tell its series apart, and who may see it.
CREATE TABLE monitoring_series (
	id       INTEGER PRIMARY KEY,
	name     TEXT NOT NULL,
	-- What the series is about: empty for the server, a disk, a mount
	-- point, an interface, a resource's ID or a check's.
	target   TEXT NOT NULL,
	-- The labels as name=value pairs joined by commas, sorted.
	labels   TEXT NOT NULL,
	-- Who may see it: server, reseller:<id> or account:<id>.
	scope    TEXT NOT NULL,
	-- The resource it is about, which forgetting the resource drops.
	resource TEXT NOT NULL DEFAULT '',
	-- When it was last written, in Unix seconds.
	last     INTEGER NOT NULL,
	UNIQUE (name, target, labels)
) STRICT;

CREATE INDEX monitoring_series_by_resource ON monitoring_series (resource);

-- One value a minute, kept for the hours the settings say.
CREATE TABLE monitoring_minutes (
	series INTEGER NOT NULL,
	-- The minute, in Unix seconds.
	t      INTEGER NOT NULL,
	v      REAL NOT NULL,
	PRIMARY KEY (series, t)
) STRICT, WITHOUT ROWID;

CREATE INDEX monitoring_minutes_by_time ON monitoring_minutes (t);

-- Hourly and daily rollups of the minutes: how many values, their sum,
-- the lowest and the highest.
CREATE TABLE monitoring_rollups (
	series INTEGER NOT NULL,
	-- The resolution in seconds: 3600 or 86400.
	res    INTEGER NOT NULL,
	t      INTEGER NOT NULL,
	n      INTEGER NOT NULL,
	sum    REAL NOT NULL,
	min    REAL NOT NULL,
	max    REAL NOT NULL,
	PRIMARY KEY (series, res, t)
) STRICT, WITHOUT ROWID;

CREATE INDEX monitoring_rollups_by_time ON monitoring_rollups (res, t);

-- Where the module's background work left off, such as how far each
-- site's access log was read.
CREATE TABLE monitoring_cursors (
	name  TEXT NOT NULL PRIMARY KEY,
	value TEXT NOT NULL
) STRICT, WITHOUT ROWID;
