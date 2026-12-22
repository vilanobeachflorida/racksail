-- Someone's inbox looks for the warnings of their own accounts, also each
-- time they open a page, and an account can have a large part of all that
-- happens on a server.
CREATE INDEX events_warnings_by_scope ON events (scope_level, scope_id, seq) WHERE severity_rank >= 2;
