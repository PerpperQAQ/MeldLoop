-- One project-level check links two issues, with one usage receipt.
INSERT IGNORE INTO pm_coordination_checks
(id,project_id,event_id,trigger_kind,left_issue,right_issue,left_ref,right_ref,revision,comparison,created_at,batch_id,model_state,connection_id,receipt)
VALUES ('check-demo-01','demo-booking','event-demo-01','rule.changed','BOOK-12','BOOK-18','demo-rule-1','demo-rule-2',1,'{}',UTC_TIMESTAMP(),'demo','completed','demo-shared',
JSON_OBJECT('id','demo-receipt-01','event_id','event-demo-01','check_id','check-demo-01','model','演示模型','usage',JSON_OBJECT('total_tokens',250)));
-- Archived synthetic frames for the demo runs. These model names identify fixtures.
INSERT IGNORE INTO run_telemetry (run_id,seq,payload) VALUES
('run-book-01',1,JSON_OBJECT('name','usage.final','receiptModel','Codex 演示模型','source',JSON_OBJECT('layer','executor','provider','codex','adapter','codex-jsonl-v1'),'usage',JSON_OBJECT('inputTokens',800,'outputTokens',200,'totalTokens',1000))),
('run-book-02',1,JSON_OBJECT('name','usage.final','receiptModel','Claude 演示模型','source',JSON_OBJECT('layer','executor','provider','claude-code','adapter','anthropic-stream-v1'),'usage',JSON_OBJECT('inputTokens',300,'outputTokens',100,'totalTokens',400)));
