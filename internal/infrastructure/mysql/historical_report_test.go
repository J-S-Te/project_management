package mysql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/j-s-te/project-management/internal/application"
	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// historicalReportDB 为历史报告补传仓储测试创建独立的内存 SQLite 表。
// 参数：t 为测试上下文。
// 返回值：已迁移台账、项目、服务项、报告版本与交付事件表的仓储。
func historicalReportDB(t *testing.T) *Repository {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err = db.AutoMigrate(&projectRecord{}, &serviceItemRecord{}, &reportRevisionRecord{}, &historyImportBatchRecord{}, &historyImportItemRecord{}, &deliveryEventRecord{}); err != nil {
		t.Fatal(err)
	}
	return NewRepository(db)
}

// seedHistoricalReportProject 写入一个历史项目和归档服务项。
// 参数：t 为测试上下文，repo 为目标仓储，tenant 为租户，suffix 用于编号后缀。
// 返回值：已写入的项目与服务项。
func seedHistoricalReportProject(t *testing.T, repo *Repository, tenant, suffix, sourceKind, reportStatus string) (projectRecord, serviceItemRecord) {
	t.Helper()
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	project := projectRecord{
		ID: "PJ-HIST-" + suffix, TenantID: tenant, SourceKind: sourceKind, SourceID: "HIST-SRC-" + suffix,
		OwnerOrgID: "org-1", Name: "历史项目" + suffix, Customer: "委托单位", Contract: "", ContractVersion: "",
		SupplementStatus: "NONE", Services: 1, Category: "等保测评", Team: "一组", Status: domain.ProjectStatusCompleted,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.db.Create(&project).Error; err != nil {
		t.Fatalf("seed project: %v", err)
	}
	item := serviceItemRecord{
		ID: "SI-HIST-" + suffix, TenantID: tenant, ProjectID: project.ID, SourceServiceID: "SRC-" + suffix,
		Batch: "2023", Site: "杭州", SiteCode: "SITE-" + suffix, Category: "等保测评", Requirement: "要求",
		System: "系统", SystemLevel: "三级", SystemStandard: "等保2.0", Special: "否", TestMode: "STANDARD",
		TeamLeadID: "lead-1", ProjectManagerID: "pm-1", ConflictStatus: "PASSED", TechReviewStatus: "NONE",
		ReportStatus: reportStatus, ReportRevision: 0, Status: domain.ProjectStatusFieldCompleted,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.db.Create(&item).Error; err != nil {
		t.Fatalf("seed service item: %v", err)
	}
	return project, item
}

// TestFindHistoricalImportRecordReturnsBatchAndAppliesScope 验证记录查询的字段来源、
// 无记录/范围外/跨租户/非历史项目统一 404。
func TestFindHistoricalImportRecordReturnsBatchAndAppliesScope(t *testing.T) {
	repo := historicalReportDB(t)
	tenant := "tenant-hist"
	importedAt := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	project, _ := seedHistoricalReportProject(t, repo, tenant, "1", "HISTORICAL", domain.ReportPhaseArchived)
	if err := repo.db.Create(&historyImportBatchRecord{
		ID: "batch-1", TenantID: tenant, Mode: "MIXED", ActorID: "admin-1", SourceName: "历史项目导入",
		TotalProjects: 1, ImportedProjects: 1, TotalItems: 1, Status: "COMMITTED",
		ContentSHA256: strings.Repeat("a", 64), CreatedAt: importedAt,
	}).Error; err != nil {
		t.Fatalf("seed batch: %v", err)
	}
	if err := repo.db.Create(&historyImportItemRecord{
		TenantID: tenant, BatchID: "batch-1", SourceID: project.SourceID, ProjectID: project.ID,
		Mode: domain.HistoricalModeArchived, ItemCount: 1, CreatedAt: importedAt.Add(-time.Minute),
	}).Error; err != nil {
		t.Fatalf("seed batch item: %v", err)
	}

	got, err := repo.FindHistoricalImportRecord(context.Background(), tenant, project.SourceID, platform.ScopeFilter{TenantID: tenant, AllowAll: true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.SourceID != project.SourceID || got.ProjectID != project.ID || got.BatchID != "batch-1" ||
		got.Mode != domain.HistoricalModeArchived || got.Status != "COMMITTED" || !got.ImportedAt.Equal(importedAt) {
		t.Fatalf("record = %+v", got)
	}
	// 模式取项目行映射的 mode（ARCHIVED），而不是批次的 MIXED。
	if got.Mode == "MIXED" {
		t.Fatalf("mode must come from pm_history_import_item, got %q", got.Mode)
	}
	// 无记录 404。
	if _, err = repo.FindHistoricalImportRecord(context.Background(), tenant, "HIST-MISSING", platform.ScopeFilter{TenantID: tenant, AllowAll: true}); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("missing error = %v, want ErrNotFound", err)
	}
	// 范围外 404。
	if _, err = repo.FindHistoricalImportRecord(context.Background(), tenant, project.SourceID, platform.ScopeFilter{TenantID: tenant, OrganizationIDs: []string{"org-other"}}); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("out-of-scope error = %v, want ErrNotFound", err)
	}
	// 范围内命中。
	if _, err = repo.FindHistoricalImportRecord(context.Background(), tenant, project.SourceID, platform.ScopeFilter{TenantID: tenant, OrganizationIDs: []string{"org-1"}}); err != nil {
		t.Fatalf("in-scope error = %v", err)
	}
	// 跨租户 404。
	otherTenant := "tenant-other"
	if _, err = repo.FindHistoricalImportRecord(context.Background(), otherTenant, project.SourceID, platform.ScopeFilter{TenantID: otherTenant, AllowAll: true}); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("cross-tenant error = %v, want ErrNotFound", err)
	}
	// 非历史项目即使被行映射引用也不能查到。
	nativeProject, _ := seedHistoricalReportProject(t, repo, tenant, "N", "CONTRACT", domain.ReportPhaseArchived)
	if err := repo.db.Create(&historyImportItemRecord{
		TenantID: tenant, BatchID: "batch-1", SourceID: nativeProject.SourceID, ProjectID: nativeProject.ID,
		Mode: domain.HistoricalModeArchived, ItemCount: 1, CreatedAt: importedAt,
	}).Error; err != nil {
		t.Fatalf("seed native mapping: %v", err)
	}
	if _, err = repo.FindHistoricalImportRecord(context.Background(), tenant, nativeProject.SourceID, platform.ScopeFilter{TenantID: tenant, AllowAll: true}); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("non-historical project error = %v, want ErrNotFound", err)
	}
}

// TestAttachHistoricalReportFileCreatesRevisionWithoutChangingItem 验证补传只新建/更新
// ACTIVE 报告版本的文件字段，不改服务项状态、不写交付事件，且重复补传覆盖同一版本。
func TestAttachHistoricalReportFileCreatesRevisionWithoutChangingItem(t *testing.T) {
	repo := historicalReportDB(t)
	tenant := "tenant-hist"
	project, item := seedHistoricalReportProject(t, repo, tenant, "1", "HISTORICAL", domain.ReportPhaseArchived)
	var before serviceItemRecord
	if err := repo.db.Where("tenant_id=? AND id=?", tenant, item.ID).Take(&before).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
	input := domain.ReportArtifactInput{FileID: "FILE-1", FileName: "历史报告.pdf", MIME: "application/pdf", Size: 1234, SHA256: strings.Repeat("b", 64)}
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, item.ID, input, now); err != nil {
		t.Fatalf("attach failed: %v", err)
	}
	var revisions []reportRevisionRecord
	if err := repo.db.Where("tenant_id=? AND subject_type='SERVICE_ITEM' AND subject_id=?", tenant, item.ID).Find(&revisions).Error; err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 1 {
		t.Fatalf("revision count = %d, want 1", len(revisions))
	}
	rev := revisions[0]
	if rev.Revision != 0 || rev.Status != domain.ReportPhaseArchived || rev.ValidityStatus != "ACTIVE" ||
		rev.FileID != input.FileID || rev.FileName != input.FileName || rev.FileMIME != input.MIME ||
		rev.FileSize != input.Size || rev.FileSHA256 != input.SHA256 || !rev.CreatedAt.Equal(now) || !rev.UpdatedAt.Equal(now) {
		t.Fatalf("revision = %+v", rev)
	}
	var after serviceItemRecord
	if err := repo.db.Where("tenant_id=? AND id=?", tenant, item.ID).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.ReportStatus != before.ReportStatus || after.ReportRevision != before.ReportRevision ||
		after.Status != before.Status || after.Version != before.Version || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("item changed: before=%+v after=%+v", before, after)
	}
	var eventCount int64
	if err := repo.db.Model(&deliveryEventRecord{}).Where("project_id=?", project.ID).Count(&eventCount).Error; err != nil {
		t.Fatal(err)
	}
	if eventCount != 0 {
		t.Fatalf("delivery events = %d, want 0", eventCount)
	}
	// 再次补传覆盖同一个 ACTIVE 版本，不新增修订。
	second := domain.ReportArtifactInput{FileID: "FILE-2", FileName: "补充报告.pdf", MIME: "application/pdf", Size: 2048, SHA256: strings.Repeat("c", 64)}
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, item.ID, second, now.Add(time.Hour)); err != nil {
		t.Fatalf("second attach failed: %v", err)
	}
	if err := repo.db.Where("tenant_id=? AND subject_type='SERVICE_ITEM' AND subject_id=?", tenant, item.ID).Find(&revisions).Error; err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 1 || revisions[0].FileID != "FILE-2" || revisions[0].FileName != second.FileName ||
		revisions[0].FileSize != second.Size || revisions[0].FileSHA256 != second.SHA256 || !revisions[0].UpdatedAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("revisions after second attach = %+v", revisions)
	}
}

// TestAttachHistoricalReportFileRejectsUnsupportedResource 验证非历史项目、非归档报告、
// 缺失服务项与无 ACTIVE 版本分别返回可读错误且不写入修订。
func TestAttachHistoricalReportFileRejectsUnsupportedResource(t *testing.T) {
	repo := historicalReportDB(t)
	tenant := "tenant-hist"
	now := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
	input := domain.ReportArtifactInput{FileID: "FILE-1", FileName: "历史报告.pdf", MIME: "application/pdf", Size: 1234, SHA256: strings.Repeat("b", 64)}

	// 缺失服务项。
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, "SI-MISSING", input, now); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("missing item error = %v, want ErrNotFound", err)
	}
	// 非历史项目。
	_, nativeItem := seedHistoricalReportProject(t, repo, tenant, "N", "CONTRACT", domain.ReportPhaseArchived)
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, nativeItem.ID, input, now); !errors.Is(err, application.ErrPrecondition) || !strings.Contains(application.UserMessage(err), "历史导入项目") {
		t.Fatalf("non-historical error = %v, want precondition", err)
	}
	var count int64
	if err := repo.db.Model(&reportRevisionRecord{}).Where("tenant_id=? AND service_item_id=?", tenant, nativeItem.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("non-historical revision count = %d, want 0", count)
	}
	// 非归档报告。
	_, compilingItem := seedHistoricalReportProject(t, repo, tenant, "C", "HISTORICAL", domain.ReportPhaseCompiling)
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, compilingItem.ID, input, now); !errors.Is(err, application.ErrPrecondition) || !strings.Contains(application.UserMessage(err), "归档") {
		t.Fatalf("non-archived error = %v, want precondition", err)
	}
	if err := repo.db.Model(&reportRevisionRecord{}).Where("tenant_id=? AND service_item_id=?", tenant, compilingItem.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("non-archived revision count = %d, want 0", count)
	}

	// 已有 ACTIVE 修订时只更新文件字段，保留版本状态与其他职责字段。
	_, archivedItem := seedHistoricalReportProject(t, repo, tenant, "E", "HISTORICAL", domain.ReportPhaseArchived)
	existing := reportRevisionRecord{
		ReviewRequired: true, TenantID: tenant, ServiceItemID: archivedItem.ID, SubjectType: "SERVICE_ITEM", SubjectID: archivedItem.ID,
		Revision: 0, Status: domain.ReportPhaseArchived, ValidityStatus: "ACTIVE",
		PreparedBy: "preparer-1", ReviewedBy: "reviewer-1", IssuedBy: "issuer-1", ArchivedBy: "archiver-1",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	}
	if err := repo.db.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, archivedItem.ID, input, now); err != nil {
		t.Fatalf("attach existing revision failed: %v", err)
	}
	var updated reportRevisionRecord
	if err := repo.db.Where("tenant_id=? AND service_item_id=? AND revision=0", tenant, archivedItem.ID).Take(&updated).Error; err != nil {
		t.Fatal(err)
	}
	if updated.ID != existing.ID || updated.FileID != input.FileID || updated.FileSHA256 != input.SHA256 ||
		updated.Status != domain.ReportPhaseArchived || updated.ValidityStatus != "ACTIVE" ||
		updated.PreparedBy != existing.PreparedBy || updated.ReviewedBy != existing.ReviewedBy || updated.ArchivedBy != existing.ArchivedBy {
		t.Fatalf("updated revision = %+v", updated)
	}

	// 当前修订只存在 VOID 行时不能伪造 ACTIVE 版本：row affected 校验返回冲突。
	_, voidItem := seedHistoricalReportProject(t, repo, tenant, "V", "HISTORICAL", domain.ReportPhaseArchived)
	voidRevision := reportRevisionRecord{
		ReviewRequired: true, TenantID: tenant, ServiceItemID: voidItem.ID, SubjectType: "SERVICE_ITEM", SubjectID: voidItem.ID,
		Revision: 0, Status: domain.ReportPhaseArchived, ValidityStatus: "VOID",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	}
	if err := repo.db.Create(&voidRevision).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.AttachHistoricalReportFile(context.Background(), tenant, voidItem.ID, input, now); !errors.Is(err, application.ErrConflict) {
		t.Fatalf("void revision error = %v, want ErrConflict", err)
	}
	var voidAfter reportRevisionRecord
	if err := repo.db.Where("tenant_id=? AND service_item_id=? AND revision=0", tenant, voidItem.ID).Take(&voidAfter).Error; err != nil {
		t.Fatal(err)
	}
	if voidAfter.FileID != "" || voidAfter.ValidityStatus != "VOID" {
		t.Fatalf("void revision mutated: %+v", voidAfter)
	}
}
