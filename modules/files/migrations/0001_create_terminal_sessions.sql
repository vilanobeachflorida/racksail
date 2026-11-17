-- The terminals people opened in the panel: the server's sign-in prompt,
-- for admins, and accounts' shells, with who opened them, from where, when
-- and for how long.
CREATE TABLE files_terminal_sessions (
	id         TEXT NOT NULL PRIMARY KEY,
	-- root or account.
	kind       TEXT NOT NULL,
	account    TEXT NOT NULL DEFAULT '',
	slug       TEXT NOT NULL DEFAULT '',
	actor      TEXT NOT NULL,
	actor_name TEXT NOT NULL DEFAULT '',
	address    TEXT NOT NULL DEFAULT '',
	-- UTC with a fixed width, so times sort as text; ended is empty while
	-- the terminal is open.
	started    TEXT NOT NULL,
	ended      TEXT NOT NULL DEFAULT '',
	reason     TEXT NOT NULL DEFAULT '',
	bytes_in   INTEGER NOT NULL DEFAULT 0,
	bytes_out  INTEGER NOT NULL DEFAULT 0,
	-- Whether what it showed is kept, and whether it showed more than
	-- what is.
	logged     INTEGER NOT NULL DEFAULT 0,
	truncated  INTEGER NOT NULL DEFAULT 0
) STRICT, WITHOUT ROWID;

CREATE INDEX files_terminal_sessions_by_started ON files_terminal_sessions (started);
CREATE INDEX files_terminal_sessions_by_account ON files_terminal_sessions (account, started);

-- What root terminals showed, in pieces as it came.
CREATE TABLE files_terminal_output (
	session TEXT NOT NULL,
	seq     INTEGER NOT NULL,
	data    BLOB NOT NULL,
	PRIMARY KEY (session, seq)
) STRICT, WITHOUT ROWID;
