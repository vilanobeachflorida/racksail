-- What made each alert fire, by a code and its figures, as JSON, for
-- screens to put in their own words; empty for alerts recorded before.
ALTER TABLE monitoring_alerts ADD COLUMN reason TEXT NOT NULL DEFAULT '';
