-- 历史项目导入运行开关（租户级，仅项目超级管理员可切换）。
--
-- 与部署能力位 PROJECT_HISTORICAL_IMPORT_ENABLED 的关系：
--   * 能力位是发版开关：关闭时整套历史导入不可用，页面上也不显示开关；
--   * 本表是运行开关：能力开启后由超级管理员按租户决定是否对外开放；
--   * 生效条件 = 能力位开启 AND enabled = 1。
-- version 是乐观锁：写方必须带上次读到的版本，避免覆盖另一位管理员的修改。

CREATE TABLE IF NOT EXISTS pm_history_import_setting (
  tenant_id VARCHAR(64) NOT NULL,
  enabled TINYINT(1) NOT NULL DEFAULT 0,
  version BIGINT NOT NULL DEFAULT 0,
  updated_by VARCHAR(64) NOT NULL DEFAULT '',
  updated_at DATETIME(3) NULL,
  PRIMARY KEY (tenant_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
