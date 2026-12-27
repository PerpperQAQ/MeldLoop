-- Rebrand only factory labels. Preserve edited project names and template owners.
SET NAMES utf8mb4;
START TRANSACTION;
UPDATE projects
SET name = 'MeldLoop 体验项目', payload = JSON_SET(payload, '$.name', 'MeldLoop 体验项目')
WHERE id = 'welcome' AND BINARY name = 'LoopForge 体验项目'
  AND BINARY JSON_UNQUOTE(JSON_EXTRACT(payload, '$.name')) = 'LoopForge 体验项目';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Workflow.owner', '平台维护')
WHERE id IN ('generic-backend-delivery','generic-frontend-delivery','issue-fix-production','generic-product-delivery')
  AND BINARY JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Workflow.owner')) = 'LoopForge';
COMMIT;
