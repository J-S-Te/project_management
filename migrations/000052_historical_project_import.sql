-- 历史项目导入：放宽来源约束、建立幂等身份与批次台账。
--
-- 背景：项目来源此前只有合同（CONTRACT）与本地委托（NATIVE）。历史项目需要第三种来源，
-- 且允许"已完结"与"进行中可继续推进"两类，因此：
--   1. chk_pm_project_source 增加 HISTORICAL 分支（无系统内合同、无范围版本）；
--   2. 生成列 historical_source_key 提供"同一历史项目只导入一次"的数据库级幂等；
--   3. historical_mode 记录导入档位，供列表筛选、报销与统计口径排除；
--   4. 批次与行映射台账支撑可追溯与后续撤销。
--
-- 已应用的 000040 迁移不可修改（迁移器按 sha256 记账），故在此重建约束。

-- 可重入：仅在约束存在时删除。若后续 ALTER 失败（DDL 隐式提交），重跑时不会因
-- "check 不存在" 卡死；后面的多子句 ALTER 在 MySQL 8.0 是单条原子 DDL。
SET @pm_hist_source_check_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.table_constraints
   WHERE table_schema = DATABASE() AND table_name = 'pm_project'
     AND constraint_name = 'chk_pm_project_source' AND constraint_type = 'CHECK') > 0,
  'ALTER TABLE pm_project DROP CHECK chk_pm_project_source',
  'SELECT 1'
);
PREPARE pm_hist_source_check_stmt FROM @pm_hist_source_check_ddl;
EXECUTE pm_hist_source_check_stmt;
DEALLOCATE PREPARE pm_hist_source_check_stmt;

ALTER TABLE pm_project
  ADD COLUMN historical_mode VARCHAR(16) NOT NULL DEFAULT '' AFTER scope_version,
  ADD COLUMN historical_source_key VARCHAR(64)
    GENERATED ALWAYS AS (CASE WHEN source_kind = 'HISTORICAL' THEN source_id ELSE NULL END) STORED,
  ADD UNIQUE KEY uq_pm_project_historical_source (tenant_id, historical_source_key),
  ADD CONSTRAINT chk_pm_project_source CHECK (
    (source_kind = 'CONTRACT' AND scope_version = 0)
    OR (source_kind = 'NATIVE' AND source_id <> '' AND scope_version >= 1
      AND contract = '' AND contract_id = '' AND contract_version = '')
    OR (source_kind = 'HISTORICAL' AND source_id <> '' AND scope_version = 0
      AND contract_id = '' AND contract_version = '')
  );

-- 导入批次：一次提交一行，记录档位、操作人与结果计数。
CREATE TABLE IF NOT EXISTS pm_history_import_batch (
  id VARCHAR(32) NOT NULL,
  tenant_id VARCHAR(64) NOT NULL,
  mode VARCHAR(16) NOT NULL,
  actor_id VARCHAR(128) NOT NULL DEFAULT '',
  source_name VARCHAR(255) NOT NULL DEFAULT '',
  total_projects INT NOT NULL DEFAULT 0,
  imported_projects INT NOT NULL DEFAULT 0,
  total_items INT NOT NULL DEFAULT 0,
  status VARCHAR(16) NOT NULL DEFAULT 'COMMITTED',
  content_sha256 CHAR(64) NOT NULL DEFAULT '',
  created_at DATETIME(3) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uq_pm_history_batch_tenant_id (tenant_id, id),
  KEY idx_pm_history_batch_tenant_time (tenant_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 批次行映射：每个历史项目一行，保留原始编号、声明状态与系统派生状态。
CREATE TABLE IF NOT EXISTS pm_history_import_item (
  tenant_id VARCHAR(64) NOT NULL,
  batch_id VARCHAR(32) NOT NULL,
  source_id VARCHAR(64) NOT NULL,
  project_id VARCHAR(32) NOT NULL,
  mode VARCHAR(16) NOT NULL,
  item_count INT NOT NULL DEFAULT 0,
  declared_status VARCHAR(32) NOT NULL DEFAULT '',
  derived_status VARCHAR(32) NOT NULL DEFAULT '',
  created_at DATETIME(3) NOT NULL,
  PRIMARY KEY (tenant_id, batch_id, source_id),
  KEY idx_pm_history_item_tenant_project (tenant_id, project_id),
  KEY idx_pm_history_item_tenant_source (tenant_id, source_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
