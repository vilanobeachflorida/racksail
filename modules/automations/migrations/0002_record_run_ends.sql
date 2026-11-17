-- When each run ended, so the runs that ended lately are counted without
-- reading every run's record. Runs recorded before have it filled in from
-- their record.
ALTER TABLE automations_runs ADD COLUMN ended TEXT NOT NULL DEFAULT '';

UPDATE automations_runs
SET ended = COALESCE(strftime('%Y-%m-%dT%H:%M:%f', json_extract(doc, '$.ended')) || '000000Z', '')
WHERE json_extract(doc, '$.ended') IS NOT NULL;

CREATE INDEX automations_runs_by_ended ON automations_runs (state, ended);
