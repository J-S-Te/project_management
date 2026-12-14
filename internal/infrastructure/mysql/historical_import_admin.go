package mysql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/j-s-te/project-management/internal/application"
	"github.com/j-s-te/project-management/internal/auditctx"
	"github.com/j-s-te/project-management/internal/domain"
	"github.com/oklog/ulid/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ReviseHistoricalProject 更正历史项目的描述性字段，生命周期字段保持不变。
// 参数：ctx 为请求，tenant 为租户，sourceID 为外部编号，input 为更正内容，actor 为操作人。
// 返回值：更新后的项目；版本不匹配返回冲突，项目不存在返回未找到。
func (r *Repository) ReviseHistoricalProject(ctx context.Context, tenant, sourceID string, input application.HistoricalProjectRevisionInput, actor string) (domain.Project, error) {
	var result domain.Project
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row projectRecord
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id=? AND source_kind=? AND source_id=?", tenant, "HISTORICAL", sourceID).
			Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return application.ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Version != input.ExpectedVersion {
			return application.ReasonError{Kind: application.ErrConflict, Reason: "历史项目已被修改，请刷新后重新更正"}
		}
		now := time.Now().UTC()
		updates := map[string]any{
			"name": input.Name, "customer": input.Customer, "due": input.Due,
			"team": input.Team, "category": input.Category,
			"version": gorm.Expr("version + 1"), "updated_at": now,
		}
		if err := tx.Model(&projectRecord{}).Where("tenant_id=? AND id=?", tenant, row.ID).Updates(updates).Error; err != nil {
			return err
		}
		row.Name, row.Customer, row.Due, row.Team, row.Category = input.Name, input.Customer, input.Due, input.Team, input.Category
		row.Version++
		row.UpdatedAt = now
		result = projectFromRecord(row)
		return saveHistoricalAdminAudit(ctx, tx, tenant, "HISTORICAL_PROJECT_REVISED", "project", row.ID, actor, now)
	})
	if err != nil {
		return domain.Project{}, err
	}
	return result, nil
}

// RevertHistoricalImportBatch 撤销一个历史导入批次。
// 参数：ctx 为请求，tenant 为租户，batchID 为批次号，actor 为操作人。
// 返回值：撤销统计；批次不可撤销或项目已有后续业务记录时返回冲突。
func (r *Repository) RevertHistoricalImportBatch(ctx context.Context, tenant, batchID, actor string) (application.HistoricalImportRevertResult, error) {
	result := application.HistoricalImportRevertResult{BatchID: batchID}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var batch historyImportBatchRecord
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=? AND id=?", tenant, batchID).Take(&batch).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return application.ErrNotFound
		}
		if err != nil {
			return err
		}
		if batch.Status != "COMMITTED" {
			return application.ReasonError{Kind: application.ErrConflict, Reason: "该批次已撤销或不可撤销"}
		}
		items := make([]historyImportItemRecord, 0, batch.TotalProjects)
		if err := tx.Where("tenant_id=? AND batch_id=?", tenant, batchID).Find(&items).Error; err != nil {
			return err
		}
		if len(items) == 0 {
			return application.ReasonError{Kind: application.ErrConflict, Reason: "批次没有可撤销的项目"}
		}
		projectIDs := make([]string, 0, len(items))
		totalItems := 0
		for _, item := range items {
			projectIDs = append(projectIDs, item.ProjectID)
			totalItems += item.ItemCount
		}
		// 撤销只在"没有任何后续业务痕迹"时允许：导入事件本身不计入，
		// 但任何人工推进、报告台账、资源用量与报销参与人都意味着项目已被使用。
		var events, reports, usages, grants int64
		if err := tx.Model(&deliveryEventRecord{}).
			Where("tenant_id=? AND project_id IN ? AND event_type <> ?", tenant, projectIDs, application.EventHistoricalProjectImported).
			Count(&events).Error; err != nil {
			return err
		}
		if err := tx.Table("pm_report_revision AS rr").
			Joins("JOIN pm_service_item AS si ON si.tenant_id = rr.tenant_id AND si.id = rr.service_item_id").
			Where("rr.tenant_id=? AND si.project_id IN ?", tenant, projectIDs).Count(&reports).Error; err != nil {
			return err
		}
		if err := tx.Table("pm_resource_usage").Where("tenant_id=? AND project_id IN ?", tenant, projectIDs).Count(&usages).Error; err != nil {
			return err
		}
		if err := tx.Table("pm_expense_participant").Where("tenant_id=? AND project_id IN ?", tenant, projectIDs).Count(&grants).Error; err != nil {
			return err
		}
		if events+reports+usages+grants > 0 {
			return application.ReasonError{Kind: application.ErrConflict, Reason: fmt.Sprintf(
				"批次内项目已有后续业务记录（推进事件 %d / 报告 %d / 资源用量 %d / 报销参与人 %d），不能撤销",
				events, reports, usages, grants)}
		}
		now := time.Now().UTC()
		if err := tx.Where("tenant_id=? AND project_id IN ?", tenant, projectIDs).Delete(&serviceItemRecord{}).Error; err != nil {
			return err
		}
		if err := tx.Where("tenant_id=? AND id IN ?", tenant, projectIDs).Delete(&projectRecord{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&historyImportBatchRecord{}).Where("tenant_id=? AND id=?", tenant, batchID).
			Update("status", "REVERTED").Error; err != nil {
			return err
		}
		if err := saveHistoricalAdminAudit(ctx, tx, tenant, "HISTORICAL_PROJECT_IMPORT_REVERTED", "historical_project_import", batchID, actor, now); err != nil {
			return err
		}
		result.RevertedProjects = len(projectIDs)
		result.RevertedItems = totalItems
		return nil
	})
	if err != nil {
		return application.HistoricalImportRevertResult{}, err
	}
	return result, nil
}

// saveHistoricalAdminAudit 为历史导入的管理动作写入事务内审计。
// 参数：ctx 为审计上下文，tx 为业务事务，tenant/action/resourceType/resourceID 为事实，actor 为操作人，now 为时间。
// 返回值：审计落库失败时返回错误并回滚事务。
func saveHistoricalAdminAudit(ctx context.Context, tx *gorm.DB, tenant, action, resourceType, resourceID, actor string, now time.Time) error {
	meta := auditctx.FromContext(ctx)
	subject := firstValue(actor, meta.ActorID)
	return tx.Create(&auditOutboxRecord{
		ID: ulid.Make().String(), TenantID: tenant, EventID: ulid.Make().String(),
		ActorID: actorPointer(subject), ActorType: "USER", Action: "PROJECT_MANAGEMENT:" + action,
		ResourceType: resourceType, ResourceID: resourceID,
		RequestID: auditRequestID(meta.RequestID), LoginIP: auditIPBytes(meta.LoginIP),
		ClientIP: auditIPBytes(meta.ClientIP), IPSource: auditIPSource(meta.IPSource),
		Result: "SUCCESS", DeliveryStatus: "pending", NextAttemptAt: now, CreatedAt: now,
	}).Error
}

// historicalActor 返回历史导入事件的 actor 标识，缺失时回退到项目负责人。
// 参数：ctx 为请求上下文，fallback 为回退标识。
// 返回值：非空 actor。
func historicalActor(ctx context.Context, fallback string) string {
	if actor := strings.TrimSpace(auditctx.FromContext(ctx).ActorID); actor != "" {
		return actor
	}
	return firstValue(fallback, "system")
}
