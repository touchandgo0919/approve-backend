ALTER TABLE approval_templates
  ADD COLUMN form_schema JSONB NOT NULL DEFAULT '[]'::jsonb
  CHECK (jsonb_typeof(form_schema) = 'array');

ALTER TABLE approval_instances
  ADD COLUMN snapshot_form_schema JSONB NOT NULL DEFAULT '[]'::jsonb
  CHECK (jsonb_typeof(snapshot_form_schema) = 'array');

CREATE TABLE approval_attachments (
  id VARCHAR(43) PRIMARY KEY,
  uploader_id BIGINT NOT NULL,
  instance_id BIGINT REFERENCES approval_instances(id),
  filename VARCHAR(255) NOT NULL,
  content_type VARCHAR(100) NOT NULL,
  size_bytes BIGINT NOT NULL CHECK (size_bytes > 0 AND size_bytes <= 10485760),
  data BYTEA NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '24 hours'),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX approval_attachments_instance_idx ON approval_attachments (instance_id) WHERE instance_id IS NOT NULL;
CREATE INDEX approval_attachments_expiry_idx ON approval_attachments (expires_at) WHERE instance_id IS NULL;
