-- The files of theme packages, by the SHA-256 of their contents, with when
-- a theme last used them or they were uploaded. Files are up to a few
-- megabytes, so the table keeps its rowid rather than holding them in the
-- primary key's tree.
CREATE TABLE theme_files (
	hash TEXT NOT NULL PRIMARY KEY,
	data BLOB NOT NULL,
	seen TEXT NOT NULL
) STRICT;

CREATE INDEX theme_files_seen ON theme_files (seen);
