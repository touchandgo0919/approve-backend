ALTER TABLE approval_templates
  ADD COLUMN permission_config JSONB NOT NULL DEFAULT '{"mode":"ALL","user_ids":[],"role_codes":[]}'::jsonb
  CHECK (jsonb_typeof(permission_config) = 'object');
