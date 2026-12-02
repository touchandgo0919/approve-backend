CREATE TABLE approval_templates (
  id BIGSERIAL PRIMARY KEY,
  name VARCHAR(100) NOT NULL,
  biz_type VARCHAR(50) NOT NULL,
  priority INT NOT NULL DEFAULT 0,
  nodes JSONB NOT NULL CHECK (jsonb_typeof(nodes) = 'array'),
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX approval_templates_match_idx ON approval_templates (biz_type, priority DESC, id) WHERE is_active;

CREATE TABLE approval_instances (
  id BIGSERIAL PRIMARY KEY,
  template_id BIGINT NOT NULL REFERENCES approval_templates(id),
  biz_type VARCHAR(50) NOT NULL,
  biz_id BIGINT NOT NULL,
  title VARCHAR(200) NOT NULL,
  applicant_id BIGINT NOT NULL,
  form_data JSONB NOT NULL CHECK (jsonb_typeof(form_data) = 'object'),
  snapshot_nodes JSONB NOT NULL CHECK (jsonb_typeof(snapshot_nodes) = 'array'),
  current_step INT NOT NULL DEFAULT 1 CHECK (current_step >= 1),
  status VARCHAR(20) NOT NULL CHECK (status IN ('PENDING','APPROVED','REJECTED','CANCELED')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX approval_instances_one_pending_idx ON approval_instances (biz_type, biz_id) WHERE status = 'PENDING';
CREATE INDEX approval_instances_applicant_idx ON approval_instances (applicant_id, created_at DESC);

CREATE TABLE approval_tasks (
  id BIGSERIAL PRIMARY KEY,
  instance_id BIGINT NOT NULL REFERENCES approval_instances(id),
  step_order INT NOT NULL CHECK (step_order >= 1),
  node_name VARCHAR(100) NOT NULL,
  approver_id BIGINT NOT NULL,
  status VARCHAR(20) NOT NULL CHECK (status IN ('PENDING','APPROVED','REJECTED','SKIPPED')),
  comment TEXT,
  action_token VARCHAR(128) UNIQUE,
  token_expires_at TIMESTAMPTZ DEFAULT (now() + interval '48 hours'),
  handled_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (instance_id, step_order, approver_id)
);
CREATE INDEX approval_tasks_my_pending_idx ON approval_tasks (approver_id, created_at DESC) WHERE status = 'PENDING';
CREATE INDEX approval_tasks_instance_idx ON approval_tasks (instance_id, step_order, id);
