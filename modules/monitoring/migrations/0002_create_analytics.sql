-- The salt of each day's visitor hashes. A salt is random, never leaves
-- the panel and goes once its day is over, so visitors can't be followed
-- from one day to the next.
CREATE TABLE monitoring_salts (
	day  TEXT NOT NULL PRIMARY KEY,
	salt BLOB NOT NULL
) STRICT, WITHOUT ROWID;

-- The visitors of the day, by a hash of the salt, the site, their address
-- and their browser, so a visitor counts once a day. They go with the
-- day's salt.
CREATE TABLE monitoring_visitors (
	site TEXT NOT NULL,
	day  TEXT NOT NULL,
	hash INTEGER NOT NULL,
	PRIMARY KEY (site, day, hash)
) STRICT, WITHOUT ROWID;

-- A site's traffic by hour.
CREATE TABLE monitoring_site_hours (
	site      TEXT NOT NULL,
	-- The hour, in Unix seconds.
	hour      INTEGER NOT NULL,
	requests  INTEGER NOT NULL DEFAULT 0,
	pageviews INTEGER NOT NULL DEFAULT 0,
	-- Visitors first seen that day in this hour, so the hours of a day add
	-- up to its visitors.
	visitors  INTEGER NOT NULL DEFAULT 0,
	bytes     INTEGER NOT NULL DEFAULT 0,
	s2xx      INTEGER NOT NULL DEFAULT 0,
	s3xx      INTEGER NOT NULL DEFAULT 0,
	s4xx      INTEGER NOT NULL DEFAULT 0,
	s5xx      INTEGER NOT NULL DEFAULT 0,
	-- How long answers took: their sum in milliseconds, and how many fell
	-- in each of the duration buckets, as a JSON array.
	dur_sum   REAL NOT NULL DEFAULT 0,
	dur_hist  TEXT NOT NULL DEFAULT '[]',
	bots      INTEGER NOT NULL DEFAULT 0,
	bot_bytes INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (site, hour)
) STRICT, WITHOUT ROWID;

-- A site's traffic by day and dimension: pages, referrers, countries,
-- devices, browsers, systems, status codes, bot classes and bots.
CREATE TABLE monitoring_site_days (
	site     TEXT NOT NULL,
	day      TEXT NOT NULL,
	dim      TEXT NOT NULL,
	key      TEXT NOT NULL,
	hits     INTEGER NOT NULL DEFAULT 0,
	visitors INTEGER NOT NULL DEFAULT 0,
	bytes    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (site, day, dim, key)
) STRICT, WITHOUT ROWID;

CREATE INDEX monitoring_site_days_by_day ON monitoring_site_days (day);

-- The regional internet registries' networks by country, compressed, for
-- visitors' countries.
CREATE TABLE monitoring_geo (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	updated    TEXT NOT NULL,
	registries TEXT NOT NULL,
	data       BLOB NOT NULL
) STRICT;
