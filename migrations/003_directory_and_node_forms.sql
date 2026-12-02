CREATE TABLE approval_users (
  id BIGSERIAL PRIMARY KEY,
  name VARCHAR(100) NOT NULL,
  department VARCHAR(100) NOT NULL DEFAULT '',
  email VARCHAR(200) NOT NULL DEFAULT '',
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX approval_users_name_idx ON approval_users (name);

CREATE TABLE approval_roles (
  id BIGSERIAL PRIMARY KEY,
  code VARCHAR(50) NOT NULL UNIQUE,
  name VARCHAR(100) NOT NULL,
  description VARCHAR(300) NOT NULL DEFAULT '',
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE approval_user_roles (
  user_id BIGINT NOT NULL REFERENCES approval_users(id),
  role_id BIGINT NOT NULL REFERENCES approval_roles(id),
  PRIMARY KEY (user_id, role_id)
);
CREATE INDEX approval_user_roles_role_idx ON approval_user_roles (role_id, user_id);

ALTER TABLE approval_templates ADD COLUMN category VARCHAR(20) NOT NULL DEFAULT 'ADMIN'
  CHECK (category IN ('ADMIN','HR','FINANCE','PROJECT'));
ALTER TABLE approval_instances ADD COLUMN category VARCHAR(20) NOT NULL DEFAULT 'ADMIN'
  CHECK (category IN ('ADMIN','HR','FINANCE','PROJECT'));
ALTER TABLE approval_tasks ADD COLUMN action_data JSONB NOT NULL DEFAULT '{}'::jsonb
  CHECK (jsonb_typeof(action_data) = 'object');
CREATE INDEX approval_instances_category_idx ON approval_instances (category, created_at DESC, id DESC);

UPDATE approval_templates SET category = CASE
  WHEN biz_type IN ('EXPENSE','FINANCE') THEN 'FINANCE'
  WHEN biz_type IN ('CONTRACT','PROJECT','PROCUREMENT') THEN 'PROJECT'
  WHEN biz_type IN ('HR','PERSONNEL') THEN 'HR'
  ELSE 'ADMIN' END;
UPDATE approval_instances i SET category = t.category FROM approval_templates t WHERE i.template_id = t.id;

INSERT INTO approval_users(id,name,department) VALUES
  (1,'演示管理员','管理部'),
  (1001,'部门主管甲','行政部'),
  (1002,'部门主管乙','行政部'),
  (1003,'财务甲','财务部'),
  (1004,'财务乙','财务部')
ON CONFLICT (id) DO NOTHING;
SELECT setval(pg_get_serial_sequence('approval_users','id'), (SELECT max(id) FROM approval_users));
INSERT INTO approval_roles(code,name,description) VALUES
  ('dept_manager','部门主管','部门审批人'),
  ('finance','财务审批','财务会签人')
ON CONFLICT (code) DO NOTHING;
INSERT INTO approval_user_roles(user_id,role_id)
SELECT u.id,r.id FROM approval_users u JOIN approval_roles r ON
  (r.code='dept_manager' AND u.id IN (1001,1002)) OR
  (r.code='finance' AND u.id IN (1003,1004))
ON CONFLICT DO NOTHING;
