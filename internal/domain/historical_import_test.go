package domain

import (
	"strings"
	"testing"
	"time"
)

// historicalProjectFixture 构造一个最小合法的历史项目输入。
// 参数：mode 为档位，status 为服务项状态，reportStatus 为报告状态。
// 返回值：可继续覆盖字段的输入。
func historicalProjectFixture(mode, status, reportStatus string) HistoricalProjectInput {
	return HistoricalProjectInput{
		SourceID: "HIST-2023-001", Name: "历史测评项目", Customer: "某客户", CustomerID: "10001",
		ManagerIdentityID: "manager-1", OwnerOrgID: "org-1", Mode: mode,
		Items: []HistoricalServiceItemInput{{
			Seq: 1, Category: "等保测评", Site: "杭州", Status: status, ReportStatus: reportStatus,
			PlannedStart: "2023-03-01", PlannedEnd: "2023-03-10",
			TeamLeadID: "lead-1", ProjectManagerID: "manager-1", EngineerIDs: []string{"eng-1"},
		}},
	}
}

func historicalCategoryEnabled(category string) bool { return category == "等保测评" }

var historicalToday = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

func TestHistoricalImportArchivedDerivesCompleted(t *testing.T) {
	plan, issues, _ := ValidateHistoricalProjectInput(
		historicalProjectFixture(HistoricalModeArchived, ProjectStatusFieldCompleted, ReportPhaseArchived),
		historicalCategoryEnabled, historicalToday)
	if len(issues) > 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if plan.DerivedStatus != ProjectStatusCompleted {
		t.Fatalf("derived = %q, want 已完成", plan.DerivedStatus)
	}
	if plan.ReportStage != ReportPhaseArchived {
		t.Fatalf("report stage = %q, want ARCHIVED", plan.ReportStage)
	}
	if plan.Project.SourceKind != "HISTORICAL" || plan.Project.ScopeVersion != 0 || plan.Project.ContractID != "" {
		t.Fatalf("unexpected project identity: %+v", plan.Project)
	}
}

func TestHistoricalImportArchivedRejectsUnarchivedReport(t *testing.T) {
	_, issues, _ := ValidateHistoricalProjectInput(
		historicalProjectFixture(HistoricalModeArchived, ProjectStatusFieldCompleted, ReportPhaseCompiling),
		historicalCategoryEnabled, historicalToday)
	if len(issues) == 0 || !strings.Contains(strings.Join(issues, "；"), "已完结档位") {
		t.Fatalf("issues = %v, want 已完结档位派生校验失败", issues)
	}
}

func TestHistoricalImportTerminatedDerivesTerminated(t *testing.T) {
	plan, issues, _ := ValidateHistoricalProjectInput(
		historicalProjectFixture(HistoricalModeTerminated, ProjectStatusTerminated, ""),
		historicalCategoryEnabled, historicalToday)
	if len(issues) > 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if plan.DerivedStatus != ProjectStatusTerminated {
		t.Fatalf("derived = %q, want 已终止", plan.DerivedStatus)
	}
}

func TestHistoricalImportTakeoverDerivesInProgress(t *testing.T) {
	plan, issues, _ := ValidateHistoricalProjectInput(
		historicalProjectFixture(HistoricalModeTakeover, ProjectStatusInProgress, ""),
		historicalCategoryEnabled, historicalToday)
	if len(issues) > 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if plan.DerivedStatus != ProjectStatusInProgress {
		t.Fatalf("derived = %q, want 实施中", plan.DerivedStatus)
	}
	if plan.Progress <= 0 || plan.Progress >= 100 {
		t.Fatalf("progress = %d, want 进行中的中间值", plan.Progress)
	}
}

func TestHistoricalImportTakeoverRequiresScheduleAndPeople(t *testing.T) {
	input := historicalProjectFixture(HistoricalModeTakeover, ProjectStatusInProgress, "")
	input.Items[0].PlannedStart, input.Items[0].PlannedEnd = "", ""
	input.Items[0].EngineerIDs = nil
	_, issues, _ := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	joined := strings.Join(issues, "；")
	for _, want := range []string{"计划开始与计划结束", "至少提供一名实施工程师"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("issues = %v, want contains %q", issues, want)
		}
	}
}

func TestHistoricalImportRejectsInvertedSchedule(t *testing.T) {
	input := historicalProjectFixture(HistoricalModeTakeover, ProjectStatusInProgress, "")
	input.Items[0].PlannedStart, input.Items[0].PlannedEnd = "2026-03-10", "2026-03-01"
	_, issues, _ := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	if len(issues) == 0 || !strings.Contains(strings.Join(issues, "；"), "计划结束必须不早于计划开始") {
		t.Fatalf("issues = %v", issues)
	}
}

func TestHistoricalImportRejectsUnknownStatusAndCategory(t *testing.T) {
	input := historicalProjectFixture(HistoricalModeTakeover, "已提交", "")
	input.Items[0].Category = "已停用类别"
	_, issues, _ := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	joined := strings.Join(issues, "；")
	for _, want := range []string{"不在允许集合内", "未启用"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("issues = %v, want contains %q", issues, want)
		}
	}
}

func TestHistoricalImportRejectsDuplicateSeq(t *testing.T) {
	input := historicalProjectFixture(HistoricalModeTakeover, ProjectStatusInProgress, "")
	second := input.Items[0]
	input.Items = append(input.Items, second)
	_, issues, _ := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	if len(issues) == 0 || !strings.Contains(strings.Join(issues, "；"), "行序号") {
		t.Fatalf("issues = %v", issues)
	}
}

func TestHistoricalImportDisplayOnlyFallsBackToDeclaredStatus(t *testing.T) {
	input := HistoricalProjectInput{
		SourceID: "HIST-2020-009", Name: "仅展示项目", Customer: "某客户", OwnerOrgID: "org-1",
		Mode: HistoricalModeDisplayOnly, DeclaredStatus: ProjectStatusCompleted,
	}
	plan, issues, _ := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	if len(issues) > 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if plan.DerivedStatus != ProjectStatusCompleted || len(plan.Items) != 0 {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestHistoricalImportDisplayOnlyRequiresDeclaredStatus(t *testing.T) {
	input := HistoricalProjectInput{
		SourceID: "HIST-2020-010", Name: "仅展示项目", Customer: "某客户", OwnerOrgID: "org-1",
		Mode: HistoricalModeDisplayOnly,
	}
	_, issues, _ := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	if len(issues) == 0 || !strings.Contains(strings.Join(issues, "；"), "declared_status") {
		t.Fatalf("issues = %v", issues)
	}
}

func TestHistoricalImportWarnsNonNumericCustomerID(t *testing.T) {
	input := historicalProjectFixture(HistoricalModeArchived, ProjectStatusFieldCompleted, ReportPhaseArchived)
	input.CustomerID = "某客户"
	_, issues, warnings := ValidateHistoricalProjectInput(input, historicalCategoryEnabled, historicalToday)
	if len(issues) != 0 {
		t.Fatalf("non-numeric customer id must be a warning, not an issue: %v", issues)
	}
	if !strings.Contains(strings.Join(warnings, "；"), "无法关联 CRM 客户历史") {
		t.Fatalf("warnings = %v", warnings)
	}
}
