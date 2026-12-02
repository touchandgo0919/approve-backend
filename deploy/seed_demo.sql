INSERT INTO approval_templates (name, biz_type, category, priority, nodes, form_schema, is_active)
SELECT '费用审批演示', 'EXPENSE', 'FINANCE', 10,
       '[{"step":1,"name":"部门主管审批","type":"OR","approver_type":"USER","targets":[1001,1002],"condition_logic":"AND","conditions":[]},{"step":2,"name":"财务终审","type":"AND","approver_type":"USER","targets":[1003,1004],"condition_logic":"AND","conditions":[{"field":"amount","op":">=","value":5000}]}]'::jsonb,
       '[{"name":"amount","label":"报销金额","type":"number","required":true},{"name":"category","label":"费用类别","type":"select","required":true,"options":["hardware","contract","travel"]},{"name":"description","label":"报销说明","type":"textarea","required":false},{"name":"receipt","label":"票据附件","type":"attachment","required":false,"max_files":3,"max_size_mb":10}]'::jsonb,
       true
WHERE NOT EXISTS (SELECT 1 FROM approval_templates WHERE name = '费用审批演示' AND biz_type = 'EXPENSE');

UPDATE approval_templates
SET form_schema='[{"name":"amount","label":"报销金额","type":"number","required":true},{"name":"category","label":"费用类别","type":"select","required":true,"options":["hardware","contract","travel"]},{"name":"description","label":"报销说明","type":"textarea","required":false},{"name":"receipt","label":"票据附件","type":"attachment","required":false,"max_files":3,"max_size_mb":10}]'::jsonb,
    updated_at=now()
WHERE name='费用审批演示' AND biz_type='EXPENSE' AND form_schema='[]'::jsonb;
