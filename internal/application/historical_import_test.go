package application

import (
	"context"
	"strings"
	"testing"

	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
)

// historicalImportRepo 是历史项目导入的最小仓储替身：
// 复用 scopeRepository 的既有接口实现，只补齐导入链路所需的三项能力。
type historicalImportRepo struct {
	scopeRepository
	existing      map[string]string
	capabilities  []domain.Capability
	plans         []domain.HistoricalProjectPlan
	calls         int
	revertedBatch string
	revised       HistoricalProjectRevisionInput
}

func (r *historicalImportRepo) RevertHistoricalImportBatch(_ context.Context, _ string, batchID string, _ string, _ platform.ScopeFilter) (HistoricalImportRevertResult, error) {
	r.revertedBatch = batchID
	return HistoricalImportRevertResult{BatchID: batchID, RevertedProjects: 1, RevertedItems: 2}, nil
}

func (r *historicalImportRepo) ReviseHistoricalProject(_ context.Context, _ string, sourceID string, input HistoricalProjectRevisionInput, _ string, _ platform.ScopeFilter) (domain.Project, error) {
	r.revised = input
	return domain.Project{ID: "PJ-2023-A", TenantID: "tenant-1", SourceKind: "HISTORICAL", SourceID: sourceID,
		Name: input.Name, Customer: input.Customer, Due: input.Due, Team: input.Team, Category: input.Category,
		Version: input.ExpectedVersion + 1}, nil
}

// frozenChecker 模拟交接冻结检查器。
type frozenChecker struct{ frozen map[string]bool }

func (c frozenChecker) ActiveFreezeUser(_ context.Context, _ string, userID string) (bool, error) {
	return c.frozen[userID], nil
}

func (r *historicalImportRepo) ListCapabilities(context.Context, string, string) ([]domain.Capability, error) {
	return r.capabilities, nil
}

func (r *historicalImportRepo) ListDetectionCategories(context.Context, string) ([]domain.DetectionCategory, error) {
	return []domain.DetectionCategory{{Category: "等保测评", Enabled: true}}, nil
}

func (r *historicalImportRepo) HistoricalProjectIDs(_ context.Context, _ string, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if projectID, ok := r.existing[id]; ok {
			out[id] = projectID
		}
	}
	return out, nil
}

func (r *historicalImportRepo) RunHistoricalImport(_ context.Context, _ ImportOperation, _ HistoricalImportBatch, plans []domain.HistoricalProjectPlan) (ImportConfirmationResult, error) {
	r.calls++
	r.plans = plans
	return ImportConfirmationResult{Imported: len(plans)}, nil
}

// historicalImportPrincipal 构造具备历史导入与建项权限的管理员主体。
// 参数：无。
// 返回值：租户全范围主体。
func historicalImportPrincipal() platform.Principal {
	return platform.Principal{
		TenantID: "tenant-1", IdentityID: "identity-1", UserID: "identity-1",
		Roles:       []string{"admin"},
		Permissions: map[string]bool{HistoricalImportPermission: true, "project.create": true},
		DataScopes:  []platform.DataScope{{ScopeType: "TENANT", ScopeID: "tenant-1"}},
	}
}

// historicalImportInput 构造一条已完结的合法导入输入。
// 参数：无。
// 返回值：可直接预览/提交的输入。
func historicalImportInput() domain.HistoricalProjectInput {
	return domain.HistoricalProjectInput{
		SourceID: "HIST-2023-001", Name: "历史测评项目", Customer: "某客户", CustomerID: "10001",
		ManagerIdentityID: "manager-1", OwnerOrgID: "org-1", Mode: domain.HistoricalModeArchived,
		Items: []domain.HistoricalServiceItemInput{{
			Seq: 1, Category: "等保测评", Site: "杭州", Status: domain.ProjectStatusFieldCompleted,
			ReportStatus: domain.ReportPhaseArchived,
		}},
	}
}

func TestPreviewHistoricalImportAcceptsArchivedProject(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Total != 1 || preview.Valid != 1 || preview.Invalid != 0 {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Rows[0].DerivedStatus != domain.ProjectStatusCompleted {
		t.Fatalf("derived = %q, want 已完成", preview.Rows[0].DerivedStatus)
	}
}

func TestPreviewHistoricalImportRejectsUnknownStatus(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	input := historicalImportInput()
	input.Mode = domain.HistoricalModeTakeover
	input.Items[0].Status = "已提交"
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 1 || len(preview.Rows[0].Errors) == 0 {
		t.Fatalf("preview = %+v", preview)
	}
	if !strings.Contains(strings.Join(preview.Rows[0].Errors, "；"), "不在允许集合内") {
		t.Fatalf("errors = %v", preview.Rows[0].Errors)
	}
}

func TestPreviewHistoricalImportRejectsAlreadyImportedSource(t *testing.T) {
	service := &Service{
		Repo:                    &historicalImportRepo{existing: map[string]string{"HIST-2023-001": "PJ-2023-AAAA"}},
		HistoricalImportEnabled: true,
	}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 1 {
		t.Fatalf("preview = %+v", preview)
	}
	joined := strings.Join(preview.Rows[0].Errors, "；")
	if !strings.Contains(joined, "已存在") {
		t.Fatalf("errors = %v", preview.Rows[0].Errors)
	}
	if strings.Contains(joined, "PJ-2023-AAAA") {
		t.Fatalf("preview must not echo internal project id: %v", preview.Rows[0].Errors)
	}
}

func TestImportHistoricalImportRejectsWhenDisabled(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}}
	_, err := service.ImportHistoricalImport(context.Background(), historicalImportPrincipal(), "key-1", "hash", []domain.HistoricalProjectInput{historicalImportInput()})
	if err == nil {
		t.Fatal("want precondition error when disabled")
	}
}

func TestImportHistoricalImportRejectsInvalidBatch(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	input := historicalImportInput()
	input.Mode = domain.HistoricalModeTakeover
	input.Items[0].Status = "已提交"
	_, err := service.ImportHistoricalImport(context.Background(), historicalImportPrincipal(), "key-1", "hash", []domain.HistoricalProjectInput{input})
	if err == nil || !strings.Contains(err.Error(), "第 1 行") {
		t.Fatalf("err = %v, want 行级校验失败", err)
	}
}

func TestImportHistoricalImportWritesPlans(t *testing.T) {
	repo := &historicalImportRepo{}
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	result, err := service.ImportHistoricalImport(context.Background(), historicalImportPrincipal(), "key-1", "hash", []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.calls != 1 || len(repo.plans) != 1 {
		t.Fatalf("store calls=%d plans=%d", repo.calls, len(repo.plans))
	}
	if result.Imported != 1 {
		t.Fatalf("result = %+v", result)
	}
	project := repo.plans[0].Project
	if project.SourceKind != "HISTORICAL" || project.ID == "" || project.Status != domain.ProjectStatusCompleted {
		t.Fatalf("project = %+v", project)
	}
	// 租户归属必须在落库前写入：漏设会让整批数据落到空租户并形成跨租户 source_id 抢占。
	if project.TenantID != "tenant-1" || project.OwnerIdentityID != "identity-1" {
		t.Fatalf("tenant=%q owner=%q", project.TenantID, project.OwnerIdentityID)
	}
	if len(repo.plans[0].Items) != 1 || repo.plans[0].Items[0].ProjectID != project.ID {
		t.Fatalf("items = %+v", repo.plans[0].Items)
	}
}

func TestPreviewHistoricalImportRequiresPermission(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	principal.Permissions = map[string]bool{"project.create": true}
	if _, err := service.PreviewHistoricalImport(context.Background(), principal, []domain.HistoricalProjectInput{historicalImportInput()}); err == nil {
		t.Fatal("want forbidden without project.history.import")
	}
}

// historicalTakeoverInput 构造一条进行中、可继续推进的导入输入。
// 参数：无。
// 返回值：已满足 TAKEOVER 必填项的输入。
func historicalTakeoverInput() domain.HistoricalProjectInput {
	return domain.HistoricalProjectInput{
		SourceID: "HIST-2026-002", Name: "在途历史项目", Customer: "某客户", CustomerID: "10002",
		ManagerIdentityID: "manager-1", OwnerOrgID: "org-1", Mode: domain.HistoricalModeTakeover,
		Items: []domain.HistoricalServiceItemInput{{
			Seq: 1, Category: "等保测评", Site: "杭州", Status: domain.ProjectStatusInProgress,
			PlannedStart: "2026-12-01", PlannedEnd: "2027-01-31",
			TeamLeadID: "lead-1", ProjectManagerID: "manager-1", EngineerIDs: []string{"eng-1"},
		}},
	}
}

func takeoverCapabilities() []domain.Capability {
	return []domain.Capability{
		{ResourceID: "lead-1", Status: "ACTIVE"},
		{ResourceID: "manager-1", Status: "ACTIVE"},
		{ResourceID: "eng-1", Status: "ACTIVE"},
	}
}

func TestPreviewHistoricalTakeoverRequiresCapabilityArchive(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalTakeoverInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 1 {
		t.Fatalf("preview = %+v", preview)
	}
	if !strings.Contains(strings.Join(preview.Rows[0].Errors, "；"), "没有有效的能力档案") {
		t.Fatalf("errors = %v", preview.Rows[0].Errors)
	}
}

func TestPreviewHistoricalTakeoverAcceptsValidPersonnel(t *testing.T) {
	service := &Service{
		Repo:                    &historicalImportRepo{capabilities: takeoverCapabilities()},
		HistoricalImportEnabled: true,
	}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalTakeoverInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Valid != 1 || preview.Rows[0].DerivedStatus != domain.ProjectStatusInProgress {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestPreviewHistoricalTakeoverRejectsFrozenPersonnel(t *testing.T) {
	service := &Service{
		Repo:                    &historicalImportRepo{capabilities: takeoverCapabilities()},
		HistoricalImportEnabled: true,
	}
	service.UseFreezeChecker(frozenChecker{frozen: map[string]bool{"eng-1": true}})
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalTakeoverInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 1 || !strings.Contains(strings.Join(preview.Rows[0].Errors, "；"), "交接冻结") {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestRevertHistoricalImportBatchRequiresPermission(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	principal.Permissions = map[string]bool{"project.create": true}
	if _, err := service.RevertHistoricalImportBatch(context.Background(), principal, "batch-1"); err == nil {
		t.Fatal("want forbidden without project.history.import")
	}
}

func TestRevertHistoricalImportBatchDelegates(t *testing.T) {
	repo := &historicalImportRepo{}
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	result, err := service.RevertHistoricalImportBatch(context.Background(), historicalImportPrincipal(), "batch-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.revertedBatch != "batch-1" || result.RevertedProjects != 1 {
		t.Fatalf("result=%+v batch=%q", result, repo.revertedBatch)
	}
}

func TestReviseHistoricalProjectValidatesInput(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	if _, err := service.ReviseHistoricalProject(context.Background(), principal, "HIST-1", HistoricalProjectRevisionInput{Customer: "客户", ExpectedVersion: 1}); err == nil {
		t.Fatal("empty name must be rejected")
	}
	if _, err := service.ReviseHistoricalProject(context.Background(), principal, "HIST-1", HistoricalProjectRevisionInput{Name: "项目", Customer: "客户"}); err == nil {
		t.Fatal("missing expected version must be rejected")
	}
}

func TestReviseHistoricalProjectDelegates(t *testing.T) {
	repo := &historicalImportRepo{}
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	project, err := service.ReviseHistoricalProject(context.Background(), historicalImportPrincipal(), "HIST-1", HistoricalProjectRevisionInput{
		Name: "更正后项目", Customer: "更正后客户", Due: "2024-01-01", Team: "一组", Category: "等保测评", ExpectedVersion: 3,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.revised.ExpectedVersion != 3 || project.Name != "更正后项目" || project.Version != 4 {
		t.Fatalf("project=%+v revised=%+v", project, repo.revised)
	}
}

// historicalImportBatchFake 记录批次列表调用参数，用于验证分页归一化。
type historicalImportBatchFake struct {
	historicalImportRepo
	gotLimit  int
	gotOffset int
	total     int64
	gotFilter platform.ScopeFilter
}

func (f *historicalImportBatchFake) ListHistoricalImportBatches(_ context.Context, _ string, limit, offset int, filter platform.ScopeFilter) ([]HistoricalImportBatchSummary, int64, error) {
	f.gotLimit, f.gotOffset, f.gotFilter = limit, offset, filter
	return []HistoricalImportBatchSummary{{ID: "batch-1"}}, f.total, nil
}

func (f *historicalImportBatchFake) GetHistoricalImportBatch(context.Context, string, string, platform.ScopeFilter) (HistoricalImportBatchDetail, error) {
	return HistoricalImportBatchDetail{}, nil
}

func TestListHistoricalImportBatchesPaginates(t *testing.T) {
	repo := &historicalImportBatchFake{total: 45}
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	page, err := service.ListHistoricalImportBatches(context.Background(), historicalImportPrincipal(), 3, 20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.gotLimit != 20 || repo.gotOffset != 40 {
		t.Fatalf("limit=%d offset=%d, want 20/40", repo.gotLimit, repo.gotOffset)
	}
	if page.Total != 45 || page.Page != 3 || page.PageSize != 20 || len(page.Items) != 1 {
		t.Fatalf("page = %+v", page)
	}
	// 非法页码/条数按默认值归一，并把第 1 页起点作为 offset。
	defaulted, err := service.ListHistoricalImportBatches(context.Background(), historicalImportPrincipal(), 0, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.gotLimit != 20 || repo.gotOffset != 0 || defaulted.Page != 1 {
		t.Fatalf("default page = %+v limit=%d offset=%d", defaulted, repo.gotLimit, repo.gotOffset)
	}
	if _, err := service.ListHistoricalImportBatches(context.Background(), platform.Principal{TenantID: "tenant-1"}, 1, 20); err == nil {
		t.Fatal("want forbidden without project.history.import")
	}
}

func TestPreviewHistoricalImportRejectsOwnerOrgOutsideSelfScope(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	// 仅 SELF 范围：没有组织范围列表，任意负责组织都不应通过（修复前该分支被整体跳过）。
	principal.DataScopes = []platform.DataScope{{ScopeType: "SELF", ScopeID: "identity-1"}}
	preview, err := service.PreviewHistoricalImport(context.Background(), principal, []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 1 || !strings.Contains(strings.Join(preview.Rows[0].Errors, "；"), "所属组织不在当前账号的数据范围内") {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestListHistoricalImportBatchesPassesScopeFilter(t *testing.T) {
	repo := &historicalImportBatchFake{total: 1}
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	principal.DataScopes = []platform.DataScope{{ScopeType: "ORG", ScopeID: "org-1"}}
	if _, err := service.ListHistoricalImportBatches(context.Background(), principal, 1, 20); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.gotFilter.AllowAll || len(repo.gotFilter.OrganizationIDs) != 1 || repo.gotFilter.OrganizationIDs[0] != "org-1" {
		t.Fatalf("filter = %+v, want ORG org-1", repo.gotFilter)
	}
}

func TestHistoricalAdminEndpointsRequireCreateRole(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	principal.Roles = []string{"viewer"}
	if _, err := service.RevertHistoricalImportBatch(context.Background(), principal, "batch-1"); err == nil {
		t.Fatal("want forbidden without project.create role")
	}
	if _, err := service.ReviseHistoricalProject(context.Background(), principal, "HIST-1", HistoricalProjectRevisionInput{
		Name: "项目", Customer: "客户", ExpectedVersion: 1,
	}); err == nil {
		t.Fatal("want forbidden without project.create role")
	}
}

func TestReviseHistoricalProjectRejectsInvalidSourceID(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	if _, err := service.ReviseHistoricalProject(context.Background(), historicalImportPrincipal(), "bad\nid", HistoricalProjectRevisionInput{
		Name: "项目", Customer: "客户", ExpectedVersion: 1,
	}); err == nil {
		t.Fatal("want validation error for control characters in source id")
	}
}

// historicalImportSettingFake 是带运行开关存储的替身：仅此类型实现 setting store，
// 避免影响其它用例默认的"无开关即按能力位"语义。
type historicalImportSettingFake struct {
	historicalImportRepo
	setting HistoricalImportSetting
	saved   HistoricalImportSetting
}

func (r *historicalImportSettingFake) GetHistoricalImportSetting(context.Context, string) (HistoricalImportSetting, error) {
	return r.setting, nil
}

func (r *historicalImportSettingFake) SetHistoricalImportSetting(_ context.Context, _ string, enabled bool, expectedVersion uint64, actor string) (HistoricalImportSetting, error) {
	if expectedVersion != r.setting.Version {
		return HistoricalImportSetting{}, ReasonError{Kind: ErrConflict, Reason: "开关已被其他管理员修改，请刷新后重试"}
	}
	r.saved = HistoricalImportSetting{Enabled: enabled, Version: r.setting.Version + 1, UpdatedBy: actor}
	r.setting = r.saved
	return r.saved, nil
}

func TestHistoricalImportSettingOnlySuperAdmin(t *testing.T) {
	service := &Service{Repo: &historicalImportSettingFake{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	if _, err := service.GetHistoricalImportSetting(context.Background(), principal); err != nil {
		t.Fatalf("admin get: %v", err)
	}
	principal.Roles = []string{"business_admin"}
	if _, err := service.GetHistoricalImportSetting(context.Background(), principal); err == nil {
		t.Fatal("non-admin must be forbidden")
	}
	if _, err := service.SetHistoricalImportSetting(context.Background(), principal, true, 0); err == nil {
		t.Fatal("non-admin set must be forbidden")
	}
}

func TestHistoricalImportSettingToggleAndCapabilityGate(t *testing.T) {
	service := &Service{Repo: &historicalImportSettingFake{}, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	setting, err := service.SetHistoricalImportSetting(context.Background(), principal, true, 0)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if !setting.Enabled || setting.Version != 1 || !setting.CapabilityEnabled {
		t.Fatalf("setting = %+v", setting)
	}
	// 版本不匹配 → 冲突。
	if _, err := service.SetHistoricalImportSetting(context.Background(), principal, false, 0); err == nil {
		t.Fatal("stale version must conflict")
	}
	service.HistoricalImportEnabled = false
	if _, err := service.SetHistoricalImportSetting(context.Background(), principal, true, 1); err == nil {
		t.Fatal("capability off must reject set")
	}
}

func TestPreviewRequiresRuntimeSwitchEnabled(t *testing.T) {
	service := &Service{Repo: &historicalImportSettingFake{}, HistoricalImportEnabled: true}
	if _, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()}); err == nil {
		t.Fatal("runtime switch off must block preview")
	}
	repo := &historicalImportSettingFake{setting: HistoricalImportSetting{Enabled: true, Version: 1}}
	service = &Service{Repo: repo, HistoricalImportEnabled: true}
	if _, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()}); err != nil {
		t.Fatalf("switch on preview: %v", err)
	}
}

type stubOrganizationDirectory struct {
	page platform.OrganizationDirectoryPage
	err  error
}

func (s stubOrganizationDirectory) ListOrganizations(context.Context) (platform.OrganizationDirectoryPage, error) {
	return s.page, s.err
}

func TestPreviewHistoricalImportWarnsDisabledOwnerOrg(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true,
		OrganizationDirectory: stubOrganizationDirectory{page: platform.OrganizationDirectoryPage{Items: []platform.OrganizationDirectoryItem{{OrganizationID: "org-1", Name: "某组织", Status: "DISABLED"}}}}}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 0 {
		t.Fatalf("warning must not block preview: %+v", preview)
	}
	if !strings.Contains(strings.Join(preview.Rows[0].Warnings, "；"), "已停用或撤销") {
		t.Fatalf("warnings = %v", preview.Rows[0].Warnings)
	}
}

func TestPreviewHistoricalImportRejectsMissingOwnerOrgWhenDirectoryAvailable(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true,
		OrganizationDirectory: stubOrganizationDirectory{page: platform.OrganizationDirectoryPage{Items: []platform.OrganizationDirectoryItem{{OrganizationID: "org-other", Status: "ACTIVE"}}}}}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Invalid != 1 || !strings.Contains(strings.Join(preview.Rows[0].Errors, "；"), "未在组织目录找到「org-1」") {
		t.Fatalf("preview = %+v", preview)
	}
}
