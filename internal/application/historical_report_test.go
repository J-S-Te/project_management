package application

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
)

// historicalReportRepo 是历史导入记录与报告补传链路的最小仓储替身。
type historicalReportRepo struct {
	historicalImportRepo
	record         HistoricalImportRecord
	recordErr      error
	recordCalls    int
	recordTenant   string
	recordSourceID string
	recordFilter   platform.ScopeFilter
	items          map[string]domain.ServiceItem
	projects       map[string]domain.Project
	getFilter      platform.ScopeFilter
	attachCalls    int
	attachTenant   string
	attachItemID   string
	attachInput    domain.ReportArtifactInput
	attachTime     time.Time
	attachErr      error
}

func (r *historicalReportRepo) FindHistoricalImportRecord(_ context.Context, tenant, sourceID string, filter platform.ScopeFilter) (HistoricalImportRecord, error) {
	r.recordCalls++
	r.recordTenant, r.recordSourceID, r.recordFilter = tenant, sourceID, filter
	if r.recordErr != nil {
		return HistoricalImportRecord{}, r.recordErr
	}
	// 模拟仓储的数据范围过滤：受限范围只允许 org-1，其余按不存在处理。
	if !filter.AllowAll {
		allowed := false
		for _, id := range filter.OrganizationIDs {
			if id == "org-1" {
				allowed = true
			}
		}
		if !allowed {
			return HistoricalImportRecord{}, ErrNotFound
		}
	}
	return r.record, nil
}

func (r *historicalReportRepo) GetServiceItem(_ context.Context, filter platform.ScopeFilter, id string) (domain.ServiceItem, error) {
	r.getFilter = filter
	if !filter.AllowAll && !containsString(filter.OrganizationIDs, "org-1") {
		return domain.ServiceItem{}, ErrNotFound
	}
	item, ok := r.items[id]
	if !ok {
		return domain.ServiceItem{}, ErrNotFound
	}
	return item, nil
}

func (r *historicalReportRepo) GetProject(_ context.Context, filter platform.ScopeFilter, id string) (domain.Project, error) {
	r.getFilter = filter
	if !filter.AllowAll && !containsString(filter.OrganizationIDs, "org-1") {
		return domain.Project{}, ErrNotFound
	}
	project, ok := r.projects[id]
	if !ok {
		return domain.Project{}, ErrNotFound
	}
	return project, nil
}

func (r *historicalReportRepo) AttachHistoricalReportFile(_ context.Context, tenantID, itemID string, input domain.ReportArtifactInput, now time.Time) error {
	r.attachCalls++
	r.attachTenant, r.attachItemID, r.attachInput, r.attachTime = tenantID, itemID, input, now
	return r.attachErr
}

// historicalReportSettingRepo 额外实现租户运行开关存储。
type historicalReportSettingRepo struct {
	*historicalReportRepo
	setting HistoricalImportSetting
}

func (r *historicalReportSettingRepo) GetHistoricalImportSetting(context.Context, string) (HistoricalImportSetting, error) {
	return r.setting, nil
}

func (r *historicalReportSettingRepo) SetHistoricalImportSetting(context.Context, string, bool, uint64, string) (HistoricalImportSetting, error) {
	return r.setting, nil
}

// historicalReportGateway 是统一文件网关替身。
type historicalReportGateway struct {
	artifact    domain.ReportArtifactInput
	err         error
	calls       int
	gotRequest  string
	gotItemID   string
	gotKind     string
	gotFileName string
	gotMIME     string
	content     []byte
}

func (g *historicalReportGateway) UploadEvidence(_ context.Context, requestID, itemID, kind, fileName, mimeType string, source io.Reader) (domain.ReportArtifactInput, error) {
	g.calls++
	g.gotRequest, g.gotItemID, g.gotKind, g.gotFileName, g.gotMIME = requestID, itemID, kind, fileName, mimeType
	g.content, _ = io.ReadAll(source)
	return g.artifact, g.err
}

func (g *historicalReportGateway) UploadImport(context.Context, string, string, string, string, io.Reader) (domain.ReportArtifactInput, error) {
	return domain.ReportArtifactInput{}, errors.New("unexpected UploadImport call")
}

func (g *historicalReportGateway) StatEvidence(context.Context, string, string, string) (platform.EvidenceMetadata, error) {
	return platform.EvidenceMetadata{}, errors.New("unexpected StatEvidence call")
}

func historicalReportFixture() (*historicalReportRepo, domain.ServiceItem, domain.Project) {
	item := domain.ServiceItem{
		ID: "SI-HIST-1", TenantID: "tenant-1", ProjectID: "PJ-HIST-1",
		ReportStatus: domain.ReportPhaseArchived, Status: domain.ProjectStatusFieldCompleted,
	}
	project := domain.Project{
		ID: "PJ-HIST-1", TenantID: "tenant-1", SourceKind: "HISTORICAL", SourceID: "HIST-2023-001",
	}
	repo := &historicalReportRepo{
		items:    map[string]domain.ServiceItem{item.ID: item},
		projects: map[string]domain.Project{project.ID: project},
	}
	return repo, item, project
}

func historicalReportArtifact() domain.ReportArtifactInput {
	return domain.ReportArtifactInput{
		FileID: "FILE-HIST-1", FileName: "历史报告.pdf", MIME: "application/pdf",
		Size: 8, SHA256: strings.Repeat("a", 64),
	}
}

func historicalReportOrgPrincipal() platform.Principal {
	principal := historicalImportPrincipal()
	principal.DataScopes = []platform.DataScope{{ScopeType: "ORG", ScopeID: "org-1"}}
	return principal
}

// TestGetHistoricalImportRecordReturnsBatch 验证命中时返回导入批次字段并携带授权范围。
func TestGetHistoricalImportRecordReturnsBatch(t *testing.T) {
	record := HistoricalImportRecord{
		SourceID: "HIST-2023-001", ProjectID: "PJ-HIST-1", BatchID: "batch-1", Mode: domain.HistoricalModeArchived,
		ImportedAt: time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC), Status: "COMMITTED",
	}
	repo, _, _ := historicalReportFixture()
	repo.record = record
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	got, err := service.GetHistoricalImportRecord(context.Background(), historicalImportPrincipal(), " HIST-2023-001 ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != record {
		t.Fatalf("record = %+v, want %+v", got, record)
	}
	if repo.recordCalls != 1 || repo.recordTenant != "tenant-1" || repo.recordSourceID != "HIST-2023-001" {
		t.Fatalf("calls=%d tenant=%q source=%q", repo.recordCalls, repo.recordTenant, repo.recordSourceID)
	}
	if !repo.recordFilter.AllowAll {
		t.Fatalf("full-scope principal must pass AllowAll filter: %+v", repo.recordFilter)
	}
}

// TestGetHistoricalImportRecordNotFoundAndOutOfScope 验证无记录与范围外都返回 ErrNotFound。
func TestGetHistoricalImportRecordNotFoundAndOutOfScope(t *testing.T) {
	record := HistoricalImportRecord{SourceID: "HIST-2023-001", ProjectID: "PJ-HIST-1", BatchID: "batch-1", Mode: "ARCHIVED", Status: "COMMITTED"}
	repo, _, _ := historicalReportFixture()
	repo.record = record
	service := &Service{Repo: repo, HistoricalImportEnabled: true}

	if _, err := service.GetHistoricalImportRecord(context.Background(), historicalReportOrgPrincipal(), "HIST-2023-001"); err != nil {
		t.Fatalf("in-scope org principal should hit record: %v", err)
	}
	outOfScope := historicalImportPrincipal()
	outOfScope.DataScopes = []platform.DataScope{{ScopeType: "ORG", ScopeID: "org-2"}}
	if _, err := service.GetHistoricalImportRecord(context.Background(), outOfScope, "HIST-2023-001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("out-of-scope error = %v, want ErrNotFound", err)
	}
	repo.recordErr = ErrNotFound
	if _, err := service.GetHistoricalImportRecord(context.Background(), historicalImportPrincipal(), "HIST-MISSING"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing record error = %v, want ErrNotFound", err)
	}
}

// TestGetHistoricalImportRecordRequiresPermissionAndValidSource 验证权限、建项角色与编号校验。
func TestGetHistoricalImportRecordRequiresPermissionAndValidSource(t *testing.T) {
	repo, _, _ := historicalReportFixture()
	service := &Service{Repo: repo, HistoricalImportEnabled: true}
	principal := historicalImportPrincipal()
	principal.Roles = []string{"viewer"}
	if _, err := service.GetHistoricalImportRecord(context.Background(), principal, "HIST-2023-001"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-create-role error = %v, want ErrForbidden", err)
	}
	principal = historicalImportPrincipal()
	principal.Permissions = map[string]bool{"project.create": true}
	if _, err := service.GetHistoricalImportRecord(context.Background(), principal, "HIST-2023-001"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("missing history permission error = %v, want ErrForbidden", err)
	}
	if _, err := service.GetHistoricalImportRecord(context.Background(), historicalImportPrincipal(), "bad\nid"); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid source id error = %v, want ErrValidation", err)
	}
	if repo.recordCalls != 0 {
		t.Fatalf("record reader must not be called after rejection, calls=%d", repo.recordCalls)
	}
}

// TestUploadHistoricalReportFileSuccess 验证补传成功时调用网关并只挂载文件元数据。
func TestUploadHistoricalReportFileSuccess(t *testing.T) {
	repo, _, _ := historicalReportFixture()
	gateway := &historicalReportGateway{artifact: historicalReportArtifact()}
	service := &Service{Repo: repo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
	content := []byte("%PDF-1.4")
	result, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), " SI-HIST-1 ", "req-1", "历史报告.pdf", "Application/PDF; charset=binary", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := HistoricalReportFileUploadResult{ItemID: "SI-HIST-1", FileID: "FILE-HIST-1", FileName: "历史报告.pdf", Size: 8, SHA256: strings.Repeat("a", 64)}
	if result != want {
		t.Fatalf("result = %+v, want %+v", result, want)
	}
	if gateway.calls != 1 || gateway.gotKind != "REPORT" || gateway.gotRequest != "req-1" || gateway.gotItemID != "SI-HIST-1" || gateway.gotMIME != "application/pdf" {
		t.Fatalf("gateway call = %+v", gateway)
	}
	if string(gateway.content) != string(content) {
		t.Fatalf("gateway content = %q", gateway.content)
	}
	if repo.attachCalls != 1 || repo.attachTenant != "tenant-1" || repo.attachItemID != "SI-HIST-1" || repo.attachInput != gateway.artifact {
		t.Fatalf("attach calls=%d tenant=%q item=%q input=%+v", repo.attachCalls, repo.attachTenant, repo.attachItemID, repo.attachInput)
	}
	if repo.getFilter.AllowAll || len(repo.getFilter.OrganizationIDs) != 1 || repo.getFilter.OrganizationIDs[0] != "org-1" {
		t.Fatalf("service item filter = %+v, want ORG org-1", repo.getFilter)
	}
	if repo.recordCalls != 0 {
		t.Fatalf("record reader must not be called on upload, calls=%d", repo.recordCalls)
	}
}

// TestUploadHistoricalReportFileRejectsNonHistoricalProject 验证非历史项目不可补传，且不调用网关/仓储写入。
func TestUploadHistoricalReportFileRejectsNonHistoricalProject(t *testing.T) {
	repo, item, project := historicalReportFixture()
	project.SourceKind = "CONTRACT"
	repo.projects[project.ID] = project
	gateway := &historicalReportGateway{artifact: historicalReportArtifact()}
	service := &Service{Repo: repo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
	_, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF"))
	if !errors.Is(err, ErrPrecondition) || !strings.Contains(UserMessage(err), "历史导入项目") {
		t.Fatalf("error = %v, want precondition mentioning 历史导入项目", err)
	}
	if gateway.calls != 0 || repo.attachCalls != 0 {
		t.Fatalf("gateway calls=%d attach calls=%d, want 0/0", gateway.calls, repo.attachCalls)
	}
}

// TestUploadHistoricalReportFileRejectsNonArchivedReport 验证仅已归档报告可补文件。
func TestUploadHistoricalReportFileRejectsNonArchivedReport(t *testing.T) {
	for _, status := range []string{domain.ReportPhaseCompiling, domain.ReportPhaseIssued, "", "NONE"} {
		repo, item, _ := historicalReportFixture()
		item.ReportStatus = status
		repo.items[item.ID] = item
		gateway := &historicalReportGateway{artifact: historicalReportArtifact()}
		service := &Service{Repo: repo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
		_, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF"))
		if !errors.Is(err, ErrPrecondition) || !strings.Contains(UserMessage(err), "归档") {
			t.Fatalf("status %q error = %v, want precondition mentioning 归档", status, err)
		}
		if gateway.calls != 0 || repo.attachCalls != 0 {
			t.Fatalf("status %q gateway calls=%d attach calls=%d, want 0/0", status, gateway.calls, repo.attachCalls)
		}
	}
}

// TestUploadHistoricalReportFileRejectsInvalidFileType 验证仅 PDF/PNG/JPEG 可补传。
func TestUploadHistoricalReportFileRejectsInvalidFileType(t *testing.T) {
	for _, mime := range []string{"text/plain", "application/msword", "application/octet-stream", "image/gif", ""} {
		repo, item, _ := historicalReportFixture()
		gateway := &historicalReportGateway{artifact: historicalReportArtifact()}
		service := &Service{Repo: repo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
		_, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告"+".pdf", mime, strings.NewReader("%PDF"))
		if !errors.Is(err, ErrValidation) || !strings.Contains(UserMessage(err), "PDF") {
			t.Fatalf("mime %q error = %v, want validation mentioning PDF", mime, err)
		}
		if gateway.calls != 0 || repo.attachCalls != 0 {
			t.Fatalf("mime %q gateway calls=%d attach calls=%d, want 0/0", mime, gateway.calls, repo.attachCalls)
		}
	}
	for _, mime := range []string{"application/pdf", "image/png", "image/jpeg"} {
		repo, item, _ := historicalReportFixture()
		artifact := historicalReportArtifact()
		artifact.MIME = mime
		gateway := &historicalReportGateway{artifact: artifact}
		service := &Service{Repo: repo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
		if _, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告", mime, strings.NewReader("%PDF")); err != nil {
			t.Fatalf("mime %q unexpected error: %v", mime, err)
		}
	}
}

// TestUploadHistoricalReportFileRejectsInvalidRequest 验证权限、范围、网关回执与大小校验。
func TestUploadHistoricalReportFileRejectsInvalidRequest(t *testing.T) {
	// 缺少历史导入权限。
	repo, item, _ := historicalReportFixture()
	gateway := &historicalReportGateway{artifact: historicalReportArtifact()}
	service := &Service{Repo: repo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
	principal := historicalReportOrgPrincipal()
	principal.Permissions = map[string]bool{"project.create": true}
	if _, err := service.UploadHistoricalReportFile(context.Background(), principal, item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("missing permission error = %v, want ErrForbidden", err)
	}
	// 有权限但不是可建项角色。
	principal = historicalReportOrgPrincipal()
	principal.Roles = []string{"engineer"}
	if _, err := service.UploadHistoricalReportFile(context.Background(), principal, item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-create-role error = %v, want ErrForbidden", err)
	}
	// 范围外服务项按不存在处理。
	outOfScope := historicalImportPrincipal()
	outOfScope.DataScopes = []platform.DataScope{{ScopeType: "ORG", ScopeID: "org-2"}}
	repo.getFilter = platform.ScopeFilter{}
	if _, err := service.UploadHistoricalReportFile(context.Background(), outOfScope, item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("out-of-scope item error = %v, want ErrNotFound", err)
	}
	// 网关回执摘要不合法时拒绝落库。
	repo, item, _ = historicalReportFixture()
	badArtifact := historicalReportArtifact()
	badArtifact.SHA256 = "not-a-sha"
	badGateway := &historicalReportGateway{artifact: badArtifact}
	service = &Service{Repo: repo, EvidenceFiles: badGateway, HistoricalImportEnabled: true}
	if _, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad artifact error = %v, want ErrValidation", err)
	}
	if repo.attachCalls != 0 {
		t.Fatalf("attach calls=%d, want 0 for bad artifact", repo.attachCalls)
	}
	// 网关回执超过 20 MiB 时拒绝落库。
	oversize := historicalReportArtifact()
	oversize.Size = uint64(MaxHistoricalReportFileBytes) + 1
	oversizeGateway := &historicalReportGateway{artifact: oversize}
	service = &Service{Repo: repo, EvidenceFiles: oversizeGateway, HistoricalImportEnabled: true}
	if _, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); !errors.Is(err, ErrValidation) || !strings.Contains(UserMessage(err), "20MB") {
		t.Fatalf("oversize artifact error = %v, want validation mentioning 20MB", err)
	}
	if repo.attachCalls != 0 {
		t.Fatalf("attach calls=%d, want 0 for oversize artifact", repo.attachCalls)
	}
	// 网关不可用时不落库并返回可读原因。
	repo, item, _ = historicalReportFixture()
	failedGateway := &historicalReportGateway{err: errors.New("gateway down")}
	service = &Service{Repo: repo, EvidenceFiles: failedGateway, HistoricalImportEnabled: true}
	if _, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); !errors.Is(err, ErrServiceTimeout) || UserMessage(err) == "" {
		t.Fatalf("gateway failure error = %v, want readable ErrServiceTimeout", err)
	}
	if repo.attachCalls != 0 {
		t.Fatalf("attach calls=%d, want 0 for gateway failure", repo.attachCalls)
	}
	// 未配置网关与仓储不支持写入时也不能产生半成品。
	service = &Service{Repo: repo, HistoricalImportEnabled: true}
	if _, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); err == nil {
		t.Fatal("nil gateway must be rejected")
	}
}

// TestUploadHistoricalReportFileRequiresRuntimeSwitch 验证租户运行开关关闭时拒绝补传。
func TestUploadHistoricalReportFileRequiresRuntimeSwitch(t *testing.T) {
	repo, item, _ := historicalReportFixture()
	settingRepo := &historicalReportSettingRepo{historicalReportRepo: repo}
	gateway := &historicalReportGateway{artifact: historicalReportArtifact()}
	service := &Service{Repo: settingRepo, EvidenceFiles: gateway, HistoricalImportEnabled: true}
	_, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF"))
	if !errors.Is(err, ErrPrecondition) || !strings.Contains(UserMessage(err), "未开启") {
		t.Fatalf("disabled runtime error = %v, want precondition mentioning 未开启", err)
	}
	if gateway.calls != 0 || repo.attachCalls != 0 {
		t.Fatalf("gateway calls=%d attach calls=%d, want 0/0", gateway.calls, repo.attachCalls)
	}
	settingRepo.setting.Enabled = true
	if _, err := service.UploadHistoricalReportFile(context.Background(), historicalReportOrgPrincipal(), item.ID, "req-1", "报告.pdf", "application/pdf", strings.NewReader("%PDF")); err != nil {
		t.Fatalf("enabled runtime unexpected error: %v", err)
	}
}
