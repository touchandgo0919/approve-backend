INSERT INTO approval_templates (name, biz_type, priority, nodes, is_active)
SELECT '费用审批演示', 'EXPENSE', 10,
       '[{"step":1,"name":"部门主管审批","type":"OR","approver_type":"USER","targets":[1001,1002],"condition_logic":"AND","conditions":[]},{"step":2,"name":"财务终审","type":"AND","approver_type":"USER","targets":[1003,1004],"condition_logic":"AND","conditions":[{"field":"amount","op":">=","value":5000}]}]'::jsonb,
       true
WHERE NOT EXISTS (SELECT 1 FROM approval_templates WHERE name = '费用审批演示' AND biz_type = 'EXPENSE');
