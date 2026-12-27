-- Synthetic reporting fixture. Only the isolated enterprise demo imports this file.
SET NAMES utf8mb4;
START TRANSACTION;
UPDATE users SET platform_role='enterprise_reader',chinese_name='企业负责人' WHERE login_name='demo-director';
INSERT IGNORE INTO users (login_name,chinese_name) VALUES ('demo-lin','林澄'),('demo-zhou','周遥'),('demo-chen','陈予');
SET @lin=(SELECT id FROM users WHERE login_name='demo-lin');
SET @zhou=(SELECT id FROM users WHERE login_name='demo-zhou');
SET @chen=(SELECT id FROM users WHERE login_name='demo-chen');
SET @now=UTC_TIMESTAMP();
SET @old=DATE_SUB(@now,INTERVAL 42 DAY);
INSERT INTO projects (id,project_key,name,payload,created_at,updated_at) VALUES
('demo-booking','BOOK','预约服务',JSON_OBJECT('id','demo-booking','key','BOOK','name','预约服务'),@now,@now),
('demo-portal','PORT','客户门户',JSON_OBJECT('id','demo-portal','key','PORT','name','客户门户'),@now,@now),
('demo-insight','DATA','经营分析',JSON_OBJECT('id','demo-insight','key','DATA','name','经营分析'),@now,@now);
INSERT INTO issues (id,project_id,title,status,assignee_user_id,payload,created_at,updated_at) VALUES
('BOOK-12','demo-booking','统一预约时长契约','done',@lin,JSON_OBJECT('operations',JSON_ARRAY(JSON_OBJECT('actorUserId',@zhou,'action','edit'))),@now,@now),
('BOOK-18','demo-booking','接入预约取消回执','in_progress',@zhou,JSON_OBJECT(),@now,@now),
('PORT-07','demo-portal','修复成员邀请过期提示','blocked',@chen,JSON_OBJECT('operations',JSON_ARRAY(JSON_OBJECT('actorUserId',@lin,'action','edit'))),@now,@now),
('DATA-04','demo-insight','发布月度用量报表','in_review',@lin,JSON_OBJECT(),@now,@now),
('DATA-02','demo-insight','归档上月成本明细','done',@chen,JSON_OBJECT(),@old,@old);
INSERT INTO runs (id,status,execution_context,usage_json,created_at,updated_at) VALUES
('run-book-01','succeeded',JSON_OBJECT('projectId','demo-booking','issueId','BOOK-12','responsibleUserId',@lin),JSON_OBJECT('inputTokens',800,'outputTokens',200,'totalTokens',1000),@now,@now),
('run-book-02','succeeded',JSON_OBJECT('projectId','demo-booking','issueId','BOOK-12','responsibleUserId',@zhou),JSON_OBJECT('inputTokens',300,'outputTokens',100,'totalTokens',400),@now,@now),
('run-book-03','succeeded',JSON_OBJECT('projectId','demo-booking','issueId','BOOK-18','responsibleUserId',@zhou),JSON_OBJECT('inputTokens',550,'outputTokens',150,'totalTokens',700),@now,@now),
('run-port-01','failed',JSON_OBJECT('projectId','demo-portal','issueId','PORT-07','responsibleUserId',@lin),JSON_OBJECT('inputTokens',240,'outputTokens',60,'totalTokens',300),@now,@now),
('run-port-02','running',JSON_OBJECT('projectId','demo-portal','issueId','PORT-07','responsibleUserId',@chen),NULL,@now,@now),
('run-data-01','succeeded',JSON_OBJECT('projectId','demo-insight','issueId','DATA-04','responsibleUserId',@lin),JSON_OBJECT('inputTokens',400,'outputTokens',100,'totalTokens',500),@now,@now),
('run-data-02','succeeded',JSON_OBJECT('projectId','demo-insight','issueId','DATA-02','responsibleUserId',@chen),JSON_OBJECT('inputTokens',600,'outputTokens',100,'totalTokens',700),@old,@old),
('run-data-agent','succeeded',JSON_OBJECT('projectId','demo-insight','issueId','DATA-04'),JSON_OBJECT('inputTokens',80,'outputTokens',20,'totalTokens',100),@now,@now);
COMMIT;
