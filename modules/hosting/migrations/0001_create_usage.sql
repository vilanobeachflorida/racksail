-- What accounts used, one row per account, meter and day: the highest
-- value measured that day, which charts and monthly reports read.
CREATE TABLE hosting_usage (
	account TEXT NOT NULL,
	meter   TEXT NOT NULL,
	-- The day, YYYY-MM-DD in UTC.
	day     TEXT NOT NULL,
	value   INTEGER NOT NULL,
	-- When the latest measurement of the day was taken, UTC with a fixed
	-- width so times sort as text.
	at      TEXT NOT NULL,
	latest  INTEGER NOT NULL,
	PRIMARY KEY (account, meter, day)
) STRICT, WITHOUT ROWID;

CREATE INDEX hosting_usage_by_day ON hosting_usage (day);

-- Where each account stands against each of its limits: since when it is
-- at its level, what the customer was last told and what was done.
CREATE TABLE hosting_limits (
	account  TEXT NOT NULL,
	meter    TEXT NOT NULL,
	level    TEXT NOT NULL,
	since    TEXT NOT NULL,
	notified TEXT NOT NULL DEFAULT '',
	acted    TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (account, meter)
) STRICT, WITHOUT ROWID;

-- The months whose usage reports went to an account's billing systems.
CREATE TABLE hosting_reports (
	account TEXT NOT NULL,
	period  TEXT NOT NULL,
	at      TEXT NOT NULL,
	PRIMARY KEY (account, period)
) STRICT, WITHOUT ROWID;
