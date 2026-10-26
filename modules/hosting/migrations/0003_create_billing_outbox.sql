-- Notices a billing connection couldn't be told, sent again with longer
-- pauses in between until it takes them or they are a week old. A notice
-- keeps its ID, so a billing system can drop one it got twice.
CREATE TABLE hosting_billing_outbox (
	connection TEXT NOT NULL,
	notice     TEXT NOT NULL,
	account    TEXT NOT NULL,
	-- The notice as JSON, as it went out the first time.
	body       TEXT NOT NULL,
	attempts   INTEGER NOT NULL,
	-- When it was first held, and when it is sent again, UTC with a fixed
	-- width so times sort as text.
	first_at   TEXT NOT NULL,
	next_at    TEXT NOT NULL,
	error      TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (connection, notice)
) STRICT, WITHOUT ROWID;

CREATE INDEX hosting_billing_outbox_due ON hosting_billing_outbox (next_at);
