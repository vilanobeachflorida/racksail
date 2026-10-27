-- What collection measured of each site and database server, one row per
-- target and round: its metrics as a JSON object, and the round's slow
-- requests by page as a JSON array, empty when there were none. Rounds are
-- minutes apart, and samples are kept for the module's retention.
CREATE TABLE performance_samples (
	target  TEXT NOT NULL,
	-- When the round measured the target, UTC with a fixed width so times
	-- sort as text.
	at      TEXT NOT NULL,
	metrics TEXT NOT NULL,
	slow    TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (target, at)
) STRICT, WITHOUT ROWID;

CREATE INDEX performance_samples_by_time ON performance_samples (at);

-- What the collectors read last of each target, so the next round measures
-- what changed since: counters, how far into PHP's request log it got, and
-- when the target's service started.
CREATE TABLE performance_state (
	target TEXT PRIMARY KEY,
	state  TEXT NOT NULL
) STRICT, WITHOUT ROWID;

-- The latest findings of each target: how its collection went, the rules'
-- suggestions and its slowest requests.
CREATE TABLE performance_findings (
	target   TEXT PRIMARY KEY,
	findings TEXT NOT NULL
) STRICT, WITHOUT ROWID;
