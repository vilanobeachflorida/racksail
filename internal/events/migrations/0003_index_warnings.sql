-- The inbox looks for warnings and worse each time someone opens a page,
-- and they are few among all that happens. With an index of their own, it
-- finds them without reading the whole timeline.
CREATE INDEX events_warnings ON events (seq) WHERE severity_rank >= 2;
