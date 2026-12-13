-- Why a delivery failed, with the error code and values that say it in
-- other languages.
ALTER TABLE notify_deliveries ADD COLUMN last_error_code TEXT NOT NULL DEFAULT '';
ALTER TABLE notify_deliveries ADD COLUMN last_error_params TEXT NOT NULL DEFAULT '';
