-- The answers of requests with an Idempotency-Key that don't go through the
-- change pipeline, such as canceling a job, kept for a day so a retry gets
-- the first answer. A body that is NULL means the first request is still
-- being answered.
CREATE TABLE answers (
	key  TEXT PRIMARY KEY,
	body TEXT,
	time TEXT NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX answers_by_time ON answers (time);
