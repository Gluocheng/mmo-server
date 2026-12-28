CREATE TABLE mmo_schema_history (
  version BIGINT NOT NULL PRIMARY KEY COMMENT '结构版本',
  db_role VARCHAR(16) NOT NULL COMMENT '库角色',
  file_name VARCHAR(128) NOT NULL COMMENT '迁移文件',
  sql_sha256 CHAR(64) NOT NULL COMMENT 'SQL 文件摘要',
  schema_sha256 CHAR(64) NOT NULL COMMENT '规范化结构摘要',
  action VARCHAR(16) NOT NULL COMMENT '成功动作',
  release_id VARCHAR(128) NOT NULL COMMENT '发布号',
  applied_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) COMMENT '完成时间'
) ENGINE=InnoDB COMMENT='已核验的结构迁移历史';
