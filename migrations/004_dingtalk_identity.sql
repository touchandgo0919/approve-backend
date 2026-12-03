ALTER TABLE approval_users ADD COLUMN dingtalk_union_id VARCHAR(128) NOT NULL DEFAULT '';
CREATE UNIQUE INDEX approval_users_dingtalk_union_id_key
  ON approval_users (dingtalk_union_id) WHERE dingtalk_union_id <> '';
