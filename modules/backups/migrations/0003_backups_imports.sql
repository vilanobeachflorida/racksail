-- The imports of archives asked for lately: the change set each one made
-- or previewed, what its job does once that change set is applied, and
-- the job once it started, so the job starts once, however the change set
-- is applied, and a retry of the request is answered with it. The account
-- it goes to, the resources it makes, what it skipped and the job's
-- arguments are JSON in detail.
CREATE TABLE backups_imports (
	id         TEXT NOT NULL PRIMARY KEY,
	change_set TEXT NOT NULL DEFAULT '',
	job        TEXT NOT NULL DEFAULT '',
	created    TEXT NOT NULL,
	detail     TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX backups_imports_by_created ON backups_imports (created);
