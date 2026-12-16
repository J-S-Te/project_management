package httpapi

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/j-s-te/project-management/internal/domain"
)

// TestHistoricalImportCSVAcceptsLatestPreviousAndLegacyProjectHeaders 验证项目表三套表头
// （最新中文、上一版中文、最初英文）都能解析，未知表头仍被拒绝。
func TestHistoricalImportCSVAcceptsLatestPreviousAndLegacyProjectHeaders(t *testing.T) {
	sets := []struct {
		name    string
		headers []string
	}{
		{name: "latest-chinese", headers: historicalProjectHeaders},
		{name: "previous-chinese", headers: historicalProjectPreviousHeaders},
		{name: "legacy-english", headers: historicalProjectLegacyHeaders},
	}
	for _, set := range sets {
		content := strings.Join(set.headers, ",") + "\nHIST-1,项目,客户,1,mgr,org,2024-01-01,团队,等保测评,,ARCHIVED,\n"
		rows, _, err := parseImportCSV([]byte(content), historicalProjectHeaderVariants, 500)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s headers rejected: rows=%d err=%v", set.name, len(rows), err)
		}
	}
	latest := strings.Join(historicalProjectHeaders, ",") + "\n"
	if _, _, err := parseImportCSV([]byte(strings.Replace(latest, "历史项目编号", "编号", 1)), historicalProjectHeaderVariants, 500); err == nil {
		t.Fatal("unknown header must be rejected")
	}
}

// TestHistoricalImportCSVAcceptsLatestPreviousAndLegacyServiceItemHeaders 验证服务项表三套表头。
func TestHistoricalImportCSVAcceptsLatestPreviousAndLegacyServiceItemHeaders(t *testing.T) {
	sets := []struct {
		name    string
		headers []string
	}{
		{name: "latest-chinese", headers: historicalServiceItemHeaders},
		{name: "previous-chinese", headers: historicalServiceItemPreviousHeaders},
		{name: "legacy-english", headers: historicalServiceItemLegacyHeaders},
	}
	row := "HIST-1,1,等保测评,杭州,site-1,第一批,,系统A,三级,等保2.0,STANDARD,现场实施完成,ARCHIVED,2024-01-01,2024-02-01,lead-1,mgr-1,eng-1,CODE1\n"
	for _, set := range sets {
		rows, _, err := parseImportCSV([]byte(strings.Join(set.headers, ",")+"\n"+row), historicalServiceItemHeaderVariants, 3000)
		if err != nil {
			t.Fatalf("%s headers rejected: %v", set.name, err)
		}
		if len(rows) != 1 || len(rows[0]) != len(set.headers) {
			t.Fatalf("%s rows = %d", set.name, len(rows))
		}
	}
}

// TestHistoricalImportTemplateUsesLatestChineseHeaders 验证模板下载内容为最新中文表头，
// 不再出现上一版内部值列名，同时三套表头列数/顺序一一对应。
func TestHistoricalImportTemplateUsesLatestChineseHeaders(t *testing.T) {
	projects := strings.Join(historicalProjectHeaders, ",")
	items := strings.Join(historicalServiceItemHeaders, ",")
	for _, want := range []string{"历史项目编号", "项目名称", "项目经理", "负责组织", "导入方式", "声明状态"} {
		if !strings.Contains(projects, want) {
			t.Fatalf("project template missing %q: %s", want, projects)
		}
	}
	for _, want := range []string{"团队负责人", "项目经理", "工程师"} {
		if !strings.Contains(items, want) {
			t.Fatalf("service item template missing %q: %s", want, items)
		}
	}
	for _, old := range []string{"项目经理身份标识", "负责组织编号", "导入档位"} {
		if strings.Contains(projects, old) {
			t.Fatalf("project template must not use previous header %q: %s", old, projects)
		}
	}
	for _, old := range []string{"团队负责人标识", "项目经理标识", "工程师标识"} {
		if strings.Contains(items, old) {
			t.Fatalf("service item template must not use previous header %q: %s", old, items)
		}
	}
	if strings.Contains(projects, "source_id") || strings.Contains(items, "report_status") {
		t.Fatal("template must use chinese headers only")
	}
	// 新模板去掉了「客户编号」列（客户名称统一填「委托单位」）；旧版中文/英文表头仍保留该列以兼容既有文件。
	if strings.Contains(strings.Join(historicalProjectHeaders, ","), "客户编号") || len(historicalProjectHeaders) != 11 {
		t.Fatalf("latest project headers must drop 客户编号 (got %d cols): %v", len(historicalProjectHeaders), historicalProjectHeaders)
	}
	for _, legacy := range []struct {
		headers []string
		key     string
	}{{historicalProjectPreviousHeaders, "客户编号"}, {historicalProjectLegacyHeaders, "customer_id"}} {
		if len(legacy.headers) != 12 || !strings.Contains(strings.Join(legacy.headers, ","), legacy.key) {
			t.Fatalf("legacy project headers must keep %s: %v", legacy.key, legacy.headers)
		}
	}
	if len(historicalServiceItemHeaders) != len(historicalServiceItemPreviousHeaders) || len(historicalServiceItemHeaders) != len(historicalServiceItemLegacyHeaders) {
		t.Fatal("service item header sets must keep the same column count")
	}
}

// TestHistoricalImportTemplateReturnsExampleCSV 验证模板响应同时包含纯表头模板和两项示例，
// 示例使用新写法（中文导入方式、组织名称、人员姓名），且示例编号满足 source_id 正则。
func TestHistoricalImportTemplateReturnsExampleCSV(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/history-import/template", nil)
	(&Handler{}).historicalImportTemplate(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var envelope struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode template response: %v", err)
	}
	for _, key := range []string{"projects_csv", "service_items_csv", "projects_example_csv", "service_items_example_csv"} {
		if strings.TrimSpace(envelope.Data[key]) == "" {
			t.Fatalf("template response missing data.%s: %s", key, recorder.Body.String())
		}
	}
	parseCSV := func(raw string) [][]string {
		t.Helper()
		records, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
		if err != nil {
			t.Fatalf("parse template csv: %v", err)
		}
		return records
	}
	// 既有纯表头模板保持 1 行。
	for key, headers := range map[string][]string{
		"projects_csv": historicalProjectHeaders, "service_items_csv": historicalServiceItemHeaders,
	} {
		records := parseCSV(envelope.Data[key])
		if len(records) != 1 || strings.Join(records[0], ",") != strings.Join(headers, ",") {
			t.Fatalf("%s must remain header-only: %v", key, records)
		}
	}
	// 示例 CSV：表头 + 1 行，列顺序与最新表头一致，且可被解析器按最新表头接受。
	projectRecords := parseCSV(envelope.Data["projects_example_csv"])
	if len(projectRecords) != 2 || strings.Join(projectRecords[0], ",") != strings.Join(historicalProjectHeaders, ",") {
		t.Fatalf("projects_example_csv must contain header + one example row: %v", projectRecords)
	}
	if len(projectRecords[1]) != len(historicalProjectHeaders) {
		t.Fatalf("project example row columns=%d want=%d", len(projectRecords[1]), len(historicalProjectHeaders))
	}
	if _, _, err := parseImportCSV([]byte(envelope.Data["projects_example_csv"]), historicalProjectHeaderVariants, domain.MaxHistoricalProjects); err != nil {
		t.Fatalf("project example rejected by parser: %v", err)
	}
	itemRecords := parseCSV(envelope.Data["service_items_example_csv"])
	if len(itemRecords) != 2 || strings.Join(itemRecords[0], ",") != strings.Join(historicalServiceItemHeaders, ",") {
		t.Fatalf("service_items_example_csv must contain header + one example row: %v", itemRecords)
	}
	if len(itemRecords[1]) != len(historicalServiceItemHeaders) {
		t.Fatalf("service item example row columns=%d want=%d", len(itemRecords[1]), len(historicalServiceItemHeaders))
	}
	if _, _, err := parseImportCSV([]byte(envelope.Data["service_items_example_csv"]), historicalServiceItemHeaderVariants, 3000); err != nil {
		t.Fatalf("service item example rejected by parser: %v", err)
	}

	projectExample := map[string]string{}
	for index, header := range historicalProjectHeaders {
		projectExample[header] = projectRecords[1][index]
	}
	if !domain.ValidHistoricalSourceID(projectExample["历史项目编号"]) {
		t.Fatalf("example source_id must match source_id pattern: %q", projectExample["历史项目编号"])
	}
	if projectExample["导入方式"] != "已完结" {
		t.Fatalf("example mode=%q want 已完结", projectExample["导入方式"])
	}
	if projectExample["负责组织"] == "" || domain.ValidHistoricalIdentity(projectExample["负责组织"]) {
		t.Fatalf("example owner org should be an organization name, got %q", projectExample["负责组织"])
	}
	if projectExample["项目经理"] == "" || domain.ValidHistoricalIdentity(projectExample["项目经理"]) {
		t.Fatalf("example project manager should be a person name, got %q", projectExample["项目经理"])
	}

	itemExample := map[string]string{}
	for index, header := range historicalServiceItemHeaders {
		itemExample[header] = itemRecords[1][index]
	}
	if itemExample["团队负责人"] == "" || domain.ValidHistoricalIdentity(itemExample["团队负责人"]) {
		t.Fatalf("example team lead should be a person name, got %q", itemExample["团队负责人"])
	}
	if itemExample["项目经理"] == "" || itemExample["项目经理"] != projectExample["项目经理"] {
		t.Fatalf("example service item project manager=%q project manager=%q", itemExample["项目经理"], projectExample["项目经理"])
	}
	if engineers := splitImportList(itemExample["工程师"]); len(engineers) == 0 || domain.ValidHistoricalIdentity(engineers[0]) {
		t.Fatalf("example engineer should be a person name, got %q", itemExample["工程师"])
	}
	if itemExample["服务项状态"] != domain.ProjectStatusFieldCompleted || itemExample["报告阶段"] != domain.ReportPhaseArchived {
		t.Fatalf("example archived item fields=%v", itemExample)
	}
	if itemExample["历史项目编号"] != projectExample["历史项目编号"] {
		t.Fatalf("example source ids differ: project=%q item=%q", projectExample["历史项目编号"], itemExample["历史项目编号"])
	}
}
