-- The health checks of services that are down, from when they went down
-- until they pass again, so a check that passes after the panel restarted
-- still says its service works again. Checks people add keep where they
-- stand in their own status.
CREATE TABLE monitoring_down (
	-- svc:<target>:<check>, as the checker names it.
	id    TEXT NOT NULL PRIMARY KEY,
	-- When it went down, UTC with a fixed width.
	since TEXT NOT NULL
) STRICT, WITHOUT ROWID;
