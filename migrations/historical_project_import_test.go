package migrations

import (
	"strings"
	"testing"
)

// TestHistoricalProjectImportMigrationExtendsSourceWithoutRewritingData 检查历史项目导入迁移的前向结构。
// 参数：t 为测试上下文。
// 返回值：无；缺少来源分支、幂等键或台账表时失败，不冒充实际 MySQL 迁移验证。
func TestHistoricalProjectImportMigrationExtendsSourceWithoutRewritingData(t *testing.T) {
	body, err := Files.ReadFile("000052_historical_project_import.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(body)
	for _, required := range []string{
		"DROP CHECK chk_pm_project_source",
		"source_kind = 'HISTORICAL'",
		"historical_source_key",
		"uq_pm_project_historical_source (tenant_id, historical_source_key)",
		"ADD COLUMN historical_mode",
		"CREATE TABLE IF NOT EXISTS pm_history_import_batch",
		"CREATE TABLE IF NOT EXISTS pm_history_import_item",
		"PRIMARY KEY (tenant_id, batch_id, source_id)",
	} {
		if !strings.Contains(sql, required) {
			t.Fatalf("missing historical import boundary %q", required)
		}
	}
	// 迁移只能新增来源与台账，绝不改写既有业务数据。
	if strings.Contains(sql, "UPDATE pm_project") || strings.Contains(sql, "DELETE FROM") {
		t.Fatal("historical import migration must not rewrite existing projects")
	}
	// 合同来源的唯一身份约束必须保留，否则合同项目会被历史来源挤掉幂等保护。
	if !strings.Contains(sql, "uq_pm_project_historical_source") || strings.Contains(sql, "DROP INDEX uq_pm_project_contract_identity") {
		t.Fatal("contract identity uniqueness must be preserved")
	}
}
