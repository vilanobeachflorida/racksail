-- What the edge last said each owner's routes served since it started, so
-- the next reading adds only what came since, and the account the owner
-- belonged to, which still takes what a route served after its owner went.
CREATE TABLE hosting_traffic (
	owner   TEXT NOT NULL PRIMARY KEY,
	-- When the edge started counting, UTC with a fixed width; a reading
	-- with another start counted from zero again.
	since   TEXT NOT NULL,
	bytes   INTEGER NOT NULL,
	account TEXT NOT NULL DEFAULT ''
) STRICT, WITHOUT ROWID;

-- What each account's sites and apps served, by calendar month in UTC.
CREATE TABLE hosting_bandwidth (
	account TEXT NOT NULL,
	-- The month, YYYY-MM.
	month   TEXT NOT NULL,
	bytes   INTEGER NOT NULL,
	PRIMARY KEY (account, month)
) STRICT, WITHOUT ROWID;
