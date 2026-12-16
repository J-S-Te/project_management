package httpapi

import (
	"strings"
	"testing"
)

// TestHistoricalImportCSVAcceptsChineseAndLegacyHeaders 验证中文表头是模板默认，
// 同时旧英文表头仍可解析（已下载旧模板的用户不受影响）。
func TestHistoricalImportCSVAcceptsChineseAndLegacyHeaders(t *testing.T) {
	cn := "历史项目编号,项目名称,委托单位,客户编号,项目经理身份标识,负责组织编号,项目期限,团队,检测类别,原合同编号,导入档位,声明状态\nHIST-1,项目,客户,1,mgr,org,2024-01-01,团队,等保测评,,ARCHIVED,\n"
	if rows, err := parseImportCSV([]byte(cn), historicalProjectHeaderVariants, 500); err != nil || len(rows) != 1 {
		t.Fatalf("chinese headers rejected: rows=%d err=%v", len(rows), err)
	}
	legacy := "source_id,name,customer,customer_id,manager_identity_id,owner_org_id,due,team,category,contract,mode,declared_status\nHIST-1,项目,客户,1,mgr,org,2024-01-01,团队,等保测评,,ARCHIVED,\n"
	if rows, err := parseImportCSV([]byte(legacy), historicalProjectHeaderVariants, 500); err != nil || len(rows) != 1 {
		t.Fatalf("legacy headers rejected: rows=%d err=%v", len(rows), err)
	}
	if _, err := parseImportCSV([]byte(strings.Replace(cn, "历史项目编号", "编号", 1)), historicalProjectHeaderVariants, 500); err == nil {
		t.Fatal("unknown header must be rejected")
	}
}

// TestHistoricalImportServiceItemChineseHeaders 验证服务项表中文表头可被识别。
func TestHistoricalImportServiceItemChineseHeaders(t *testing.T) {
	row := strings.Join(historicalServiceItemHeaders, ",") + "\n" +
		"HIST-1,1,等保测评,杭州,site-1,第一批,,系统A,三级,等保2.0,STANDARD,现场实施完成,ARCHIVED,2024-01-01,2024-02-01,lead-1,mgr-1,eng-1,CODE1\n"
	rows, err := parseImportCSV([]byte(row), historicalServiceItemHeaderVariants, 3000)
	if err != nil {
		t.Fatalf("service item chinese headers rejected: %v", err)
	}
	if len(rows) != 1 || len(rows[0]) != len(historicalServiceItemHeaders) {
		t.Fatalf("rows = %d", len(rows))
	}
}

// TestHistoricalImportTemplateUsesChineseHeaders 验证模板下载内容为中文表头。
func TestHistoricalImportTemplateUsesChineseHeaders(t *testing.T) {
	projects := strings.Join(historicalProjectHeaders, ",")
	items := strings.Join(historicalServiceItemHeaders, ",")
	for _, want := range []string{"历史项目编号", "项目名称", "导入档位", "声明状态"} {
		if !strings.Contains(projects, want) {
			t.Fatalf("project template missing %q: %s", want, projects)
		}
	}
	if strings.Contains(projects, "source_id") || strings.Contains(items, "report_status") {
		t.Fatal("template must use chinese headers only")
	}
	if len(historicalProjectHeaders) != len(historicalProjectLegacyHeaders) || len(historicalServiceItemHeaders) != len(historicalServiceItemLegacyHeaders) {
		t.Fatal("chinese and legacy headers must keep the same column count/order")
	}
}
