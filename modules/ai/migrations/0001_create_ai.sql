-- Conversations with the assistant, each its person's own, with the
-- permission mode it runs in and the model it last used.
CREATE TABLE ai_conversations (
	id      TEXT NOT NULL PRIMARY KEY,
	user    TEXT NOT NULL,
	account TEXT NOT NULL DEFAULT '',
	title   TEXT NOT NULL DEFAULT '',
	mode    TEXT NOT NULL,
	model   TEXT NOT NULL DEFAULT '',
	-- Times are UTC with a fixed width, so they sort as text.
	created TEXT NOT NULL,
	updated TEXT NOT NULL
) STRICT;

CREATE INDEX ai_conversations_by_user ON ai_conversations (user, updated);
CREATE INDEX ai_conversations_by_updated ON ai_conversations (updated);

-- The messages of a conversation in order: what the person wrote, what
-- the assistant answered and the tools it ran, as JSON in body.
CREATE TABLE ai_messages (
	conversation TEXT NOT NULL,
	seq          INTEGER NOT NULL,
	role         TEXT NOT NULL,
	body         TEXT NOT NULL,
	created      TEXT NOT NULL,
	PRIMARY KEY (conversation, seq)
) STRICT;

-- The tokens each answer took, by person, account, provider, model and
-- job, which budgets and the usage screen count.
CREATE TABLE ai_usage (
	id       INTEGER PRIMARY KEY,
	at       TEXT NOT NULL,
	user     TEXT NOT NULL,
	account  TEXT NOT NULL DEFAULT '',
	provider TEXT NOT NULL,
	model    TEXT NOT NULL,
	job      TEXT NOT NULL,
	input    INTEGER NOT NULL,
	output   INTEGER NOT NULL
) STRICT;

CREATE INDEX ai_usage_by_account ON ai_usage (account, at);
CREATE INDEX ai_usage_by_at ON ai_usage (at);

-- What speed tests measured of each local model, as JSON. The model's
-- reconciler copies it into its status.
CREATE TABLE ai_speeds (
	model  TEXT NOT NULL PRIMARY KEY,
	result TEXT NOT NULL,
	tested TEXT NOT NULL
) STRICT;
