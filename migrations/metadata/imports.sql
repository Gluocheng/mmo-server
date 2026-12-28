CREATE TABLE mmo_config_imports (
  release_id VARCHAR(128) NOT NULL PRIMARY KEY COMMENT '本次导入发布号',
  previous_release_id VARCHAR(128) NOT NULL COMMENT '前次导入号，首次为空',
  package_sha256 CHAR(64) NOT NULL COMMENT '配表包摘要',
  before_version BIGINT NOT NULL COMMENT '导入前内容版本，无版本行为零',
  after_version BIGINT NOT NULL UNIQUE COMMENT '导入后内容版本',
  before_sha256 CHAR(64) NOT NULL COMMENT '旧行集摘要',
  after_sha256 CHAR(64) NOT NULL COMMENT '新行集摘要',
  imported_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) COMMENT '导入时间'
) ENGINE=InnoDB COMMENT='配置内容导入事务回执';
