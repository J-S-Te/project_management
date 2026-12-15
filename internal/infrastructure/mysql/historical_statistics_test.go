package mysql

import (
	"os"
	"strings"
	"testing"
)

// TestHistoricalStatisticsExclusionAppliedToSnapshot 断言项目快照查询排除"仅展示"历史项目。
// 参数：t 为测试上下文。
// 返回值：无；快照缺少排除条件时失败（会把不可信数据算进数析指标）。
func TestHistoricalStatisticsExclusionAppliedToSnapshot(t *testing.T) {
	var records []projectRecord
	statement := snapshotProjectsQuery(dryRunDB(t), "tenant-1", "", 10).Find(&records).Statement
	sql := statement.SQL.String()
	for _, expected := range []string{"source_kind = 'HISTORICAL'", "historical_mode = 'DISPLAY_ONLY'"} {
		if !strings.Contains(sql, expected) {
			t.Fatalf("snapshot SQL missing %q: %s", expected, sql)
		}
	}
}

// TestHistoricalStatisticsExclusionHelperShape 断言语义：只排除 HISTORICAL + DISPLAY_ONLY。
// 参数：t 为测试上下文。
// 返回值：无；条件写反或漏掉来源判断时失败。
func TestHistoricalStatisticsExclusionHelperShape(t *testing.T) {
	var records []projectRecord
	sql := applyHistoricalStatisticsExclusion(dryRunDB(t).Model(&projectRecord{})).Find(&records).Statement.SQL.String()
	if !strings.Contains(sql, "NOT (pm_project.source_kind = 'HISTORICAL' AND pm_project.historical_mode = 'DISPLAY_ONLY')") {
		t.Fatalf("unexpected exclusion SQL: %s", sql)
	}
}

// TestStatisticsQueriesAllExcludeDisplayOnly 防止新增统计入口漏掉排除条件。
// 参数：t 为测试上下文。
// 返回值：无；任一统计查询未调用统一排除助手时失败。
func TestStatisticsQueriesAllExcludeDisplayOnly(t *testing.T) {
	for _, file := range []string{"monitoring.go", "repository.go", "project_snapshot.go"} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), "applyHistoricalStatisticsExclusion(") {
			t.Fatalf("%s 未调用 applyHistoricalStatisticsExclusion：仅展示历史项目会进入统计", file)
		}
	}
}
