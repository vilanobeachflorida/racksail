-- What scans found, the files moved into quarantine, the runs of scans,
-- and integrity monitoring's baseline and last check. Each row keeps its
-- record as JSON in doc; the columns beside it are what lists filter and
-- sort by.
CREATE TABLE security_records (
	kind    TEXT NOT NULL,
	id      TEXT NOT NULL,
	-- The account the record is about, or '' for the server's own.
	account TEXT NOT NULL DEFAULT '',
	-- What lists narrow by: a finding's or a run's state.
	state   TEXT NOT NULL DEFAULT '',
	-- The scan or integrity resource the record belongs to.
	owner   TEXT NOT NULL DEFAULT '',
	-- Times are UTC with a fixed width, so they sort as text.
	at      TEXT NOT NULL,
	doc     TEXT NOT NULL,
	PRIMARY KEY (kind, id)
) STRICT;

CREATE INDEX security_records_by_account ON security_records (kind, account, at);
CREATE INDEX security_records_by_owner ON security_records (kind, owner, at);
CREATE INDEX security_records_by_at ON security_records (kind, at);
