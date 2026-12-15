package mysql

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/j-s-te/project-management/internal/application"
	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// FindHistoricalImportRecord 读取历史项目来自哪个导入批次。
// 参数：ctx 为请求，tenant 为租户，sourceID 为外部历史项目编号，filter 为数据范围。
// 返回值：导入记录；项目不存在、不是 HISTORICAL 或超出数据范围统一返回 ErrNotFound。
func (r *Repository) FindHistoricalImportRecord(ctx context.Context, tenant, sourceID string, filter platform.ScopeFilter) (application.HistoricalImportRecord, error) {
	var row struct {
		SourceID   string    `gorm:"column:source_id"`
		ProjectID  string    `gorm:"column:project_id"`
		BatchID    string    `gorm:"column:batch_id"`
		Mode       string    `gorm:"column:mode"`
		Status     string    `gorm:"column:status"`
		ImportedAt time.Time `gorm:"column:imported_at"`
	}
	query := r.db.WithContext(ctx).Table("pm_history_import_item AS hi").
		Select("hi.source_id, hi.project_id, hi.batch_id, hi.mode, b.status AS status, b.created_at AS imported_at").
		Joins("JOIN pm_history_import_batch AS b ON b.tenant_id = hi.tenant_id AND b.id = hi.batch_id").
		Joins("JOIN pm_project AS p ON p.tenant_id = hi.tenant_id AND p.id = hi.project_id").
		Where("hi.tenant_id = ? AND hi.source_id = ? AND p.source_kind = ? AND p.source_id = hi.source_id", tenant, sourceID, "HISTORICAL")
	if !filter.AllowAll {
		// 项目必须在调用者数据范围内；范围外与不存在同样返回 404，避免泄漏项目存在性。
		scoped := applyProjectScope(r.db.WithContext(ctx).Model(&projectRecord{}).Select("id"), filter, "pm_project")
		query = query.Where("hi.project_id IN (?)", scoped)
	}
	err := query.Order("b.created_at DESC, b.id DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return application.HistoricalImportRecord{}, application.ErrNotFound
	}
	if err != nil {
		return application.HistoricalImportRecord{}, err
	}
	return application.HistoricalImportRecord{
		SourceID: row.SourceID, ProjectID: row.ProjectID, BatchID: row.BatchID,
		Mode: row.Mode, ImportedAt: row.ImportedAt, Status: row.Status,
	}, nil
}

// AttachHistoricalReportFile 把补传文件元数据挂到历史服务项目前有效的报告版本。
// 参数：ctx 为请求，tenantID/itemID 为服务项身份，input 为网关回执的文件元数据，now 为写入时刻。
// 返回值：项不存在返回 ErrNotFound，非历史项目/报告未归档返回前置条件错误，
// 有效修订不存在或并发变化返回 ErrConflict。事务只更新报告版本文件字段，
// 不修改服务项状态、不写交付事件。
func (r *Repository) AttachHistoricalReportFile(ctx context.Context, tenantID, itemID string, input domain.ReportArtifactInput, now time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var item serviceItemRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND id = ?", tenantID, itemID).Take(&item).Error; err != nil {
			return mapNotFound(err)
		}
		var project projectRecord
		if err := tx.Where("tenant_id = ? AND id = ?", tenantID, item.ProjectID).Take(&project).Error; err != nil {
			return mapNotFound(err)
		}
		if project.SourceKind != "HISTORICAL" {
			return application.PreconditionError("仅历史导入项目支持补传归档报告文件")
		}
		if strings.ToUpper(strings.TrimSpace(item.ReportStatus)) != domain.ReportPhaseArchived {
			return application.PreconditionError("仅已归档的历史报告可补传文件")
		}
		if err := ensureReportRevision(tx, &item, now); err != nil {
			return err
		}
		result := tx.Model(&reportRevisionRecord{}).
			Where("tenant_id = ? AND subject_type = 'SERVICE_ITEM' AND subject_id = ? AND revision = ? AND validity_status = 'ACTIVE'", tenantID, itemID, item.ReportRevision).
			Updates(map[string]any{
				"file_id": input.FileID, "file_name": input.FileName, "file_mime": input.MIME,
				"file_size": input.Size, "file_sha256": input.SHA256, "updated_at": now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return application.ErrConflict
		}
		return nil
	})
}
