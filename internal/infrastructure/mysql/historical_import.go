package mysql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/j-s-te/project-management/internal/application"
	"github.com/j-s-te/project-management/internal/auditctx"
	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
	"github.com/oklog/ulid/v2"
	"gorm.io/gorm"
)

// historyImportBatchRecord 是历史项目导入批次台账。
type historyImportBatchRecord struct {
	ID               string    `gorm:"column:id;primaryKey;size:32"`
	TenantID         string    `gorm:"column:tenant_id;size:64;not null"`
	Mode             string    `gorm:"column:mode;size:16;not null"`
	ActorID          string    `gorm:"column:actor_id;size:128;not null;default:''"`
	SourceName       string    `gorm:"column:source_name;size:255;not null;default:''"`
	TotalProjects    int       `gorm:"column:total_projects;not null"`
	ImportedProjects int       `gorm:"column:imported_projects;not null"`
	TotalItems       int       `gorm:"column:total_items;not null"`
	Status           string    `gorm:"column:status;size:16;not null"`
	ContentSHA256    string    `gorm:"column:content_sha256;type:char(64);not null;default:''"`
	CreatedAt        time.Time `gorm:"column:created_at;not null"`
}

func (historyImportBatchRecord) TableName() string { return "pm_history_import_batch" }

// historyImportItemRecord 是批次内每个历史项目的行映射。
type historyImportItemRecord struct {
	TenantID       string    `gorm:"column:tenant_id;primaryKey;size:64"`
	BatchID        string    `gorm:"column:batch_id;primaryKey;size:32"`
	SourceID       string    `gorm:"column:source_id;primaryKey;size:64"`
	ProjectID      string    `gorm:"column:project_id;size:32;not null"`
	Mode           string    `gorm:"column:mode;size:16;not null"`
	ItemCount      int       `gorm:"column:item_count;not null"`
	DeclaredStatus string    `gorm:"column:declared_status;size:32;not null;default:''"`
	DerivedStatus  string    `gorm:"column:derived_status;size:32;not null;default:''"`
	CreatedAt      time.Time `gorm:"column:created_at;not null"`
}

func (historyImportItemRecord) TableName() string { return "pm_history_import_item" }

// HistoricalProjectIDs 返回已导入的历史项目编号到项目 ID 的映射。
// 参数：ctx 为请求，tenant 为租户，sourceIDs 为待查询编号。
// 返回值：命中映射；存储故障原样返回。
func (r *Repository) HistoricalProjectIDs(ctx context.Context, tenant string, sourceIDs []string) (map[string]string, error) {
	result := make(map[string]string, len(sourceIDs))
	if len(sourceIDs) == 0 {
		return result, nil
	}
	type row struct {
		SourceID  string `gorm:"column:source_id"`
		ProjectID string `gorm:"column:id"`
	}
	rows := make([]row, 0, len(sourceIDs))
	err := r.db.WithContext(ctx).Model(&projectRecord{}).
		Select("source_id, id").
		Where("tenant_id = ? AND source_kind = ? AND source_id IN ?", tenant, "HISTORICAL", sourceIDs).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, item := range rows {
		result[item.SourceID] = item.ProjectID
	}
	return result, nil
}

// RunHistoricalImport 在单个事务内写入整批历史项目并登记幂等台账。
// 参数：ctx 为请求，op 为幂等操作，batch 为批次元数据，plans 为已校验的导入计划。
// 返回值：导入结果；任一行失败整批回滚，同键重放返回首次响应。
func (r *Repository) RunHistoricalImport(ctx context.Context, op application.ImportOperation, batch application.HistoricalImportBatch, plans []domain.HistoricalProjectPlan) (application.ImportConfirmationResult, error) {
	if len(plans) == 0 || op.TenantID == "" || op.IdempotencyKey == "" || batch.ID == "" {
		return application.ImportConfirmationResult{}, application.ErrValidation
	}
	// 租户归属不变量：计划必须显式绑定调用主体租户，否则拒绝而不是写入空租户。
	for _, plan := range plans {
		if plan.Project.TenantID == "" || plan.Project.TenantID != op.TenantID {
			return application.ImportConfirmationResult{}, application.ErrValidation
		}
	}
	if existing, found, err := r.findImportOperation(ctx, op.TenantID, op.IdempotencyKey); err != nil {
		return application.ImportConfirmationResult{}, err
	} else if found {
		if existing.OperationType != op.OperationType || existing.RequestHash != op.RequestHash {
			return application.ImportConfirmationResult{}, application.IdempotencyConflictError("该 Idempotency-Key 已用于另一份导入内容，请重新预检后再确认")
		}
		var replayed application.ImportConfirmationResult
		if strings.TrimSpace(existing.ResponseJSON) != "" {
			if err := json.Unmarshal([]byte(existing.ResponseJSON), &replayed); err != nil {
				return application.ImportConfirmationResult{}, fmt.Errorf("historical import response unavailable: %w", err)
			}
		}
		return replayed, nil
	}

	result := application.ImportConfirmationResult{Rows: make([]application.ImportOutcomeRow, 0, len(plans))}
	for index, plan := range plans {
		result.Rows = append(result.Rows, application.ImportOutcomeRow{
			RowNo:  index + 1,
			Status: "IMPORTED",
			Message: fmt.Sprintf("项目 %s 已导入（%s，派生状态：%s）",
				plan.Project.ID, plan.Mode, plan.DerivedStatus),
		})
	}
	result.Imported = len(plans)

	mode := plans[0].Mode
	for _, plan := range plans {
		if plan.Mode != mode {
			mode = "MIXED"
			break
		}
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&historyImportBatchRecord{
			ID: batch.ID, TenantID: op.TenantID, Mode: mode, ActorID: auditActorID(ctx),
			SourceName: batch.SourceName, TotalProjects: len(plans), ImportedProjects: len(plans),
			TotalItems: batch.TotalItems, Status: "COMMITTED", ContentSHA256: batch.ContentSHA256,
			CreatedAt: op.CreatedAt,
		}).Error; err != nil {
			return err
		}
		for _, plan := range plans {
			if err := saveHistoricalProjectRows(ctx, tx, batch.ID, plan); err != nil {
				return err
			}
		}
		payload, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			return marshalErr
		}
		if createErr := tx.Create(&importOperationRecord{
			ID: op.ID, TenantID: op.TenantID, IdempotencyKey: op.IdempotencyKey,
			OperationType: op.OperationType, RequestHash: op.RequestHash,
			ResponseJSON: string(payload), CreatedAt: op.CreatedAt,
		}).Error; createErr != nil {
			if isDuplicateKey(createErr) {
				return errImportOperationRecorded
			}
			return createErr
		}
		return nil
	})
	if errors.Is(err, errImportOperationRecorded) {
		existing, found, readErr := r.findImportOperation(ctx, op.TenantID, op.IdempotencyKey)
		if readErr != nil {
			return application.ImportConfirmationResult{}, readErr
		}
		if !found {
			return application.ImportConfirmationResult{}, err
		}
		// 并发回退分支同样必须比对操作类型与请求摘要：同键不同内容只能冲突，
		// 绝不能把先到者的成功结果当成后到者的结果回放。
		if existing.OperationType != op.OperationType || existing.RequestHash != op.RequestHash {
			return application.ImportConfirmationResult{}, application.IdempotencyConflictError("该 Idempotency-Key 已用于另一份导入内容，请重新预检后再确认")
		}
		var replayed application.ImportConfirmationResult
		if strings.TrimSpace(existing.ResponseJSON) != "" {
			if unmarshalErr := json.Unmarshal([]byte(existing.ResponseJSON), &replayed); unmarshalErr != nil {
				return application.ImportConfirmationResult{}, unmarshalErr
			}
		}
		return replayed, nil
	}
	if err != nil {
		return application.ImportConfirmationResult{}, err
	}
	return result, nil
}

// saveHistoricalProjectRows 保存一个历史项目、其服务项与行映射，并写入审计意图。
// 参数：ctx 为请求，tx 为业务事务，batchID 为批次号，plan 为导入计划。
// 返回值：任一写入失败返回错误，使整批回滚。
func saveHistoricalProjectRows(ctx context.Context, tx *gorm.DB, batchID string, plan domain.HistoricalProjectPlan) error {
	project := plan.Project
	row := projectRecord{
		ID: project.ID, TenantID: project.TenantID, SourceKind: "HISTORICAL", SourceID: project.SourceID,
		ScopeVersion: 0, HistoricalMode: plan.Mode,
		OwnerOrgID: project.OwnerOrgID, Name: project.Name, Customer: project.Customer, CustomerID: project.CustomerID,
		Contract: project.Contract, ContractID: "", ContractVersion: "",
		SupplementStatus: "NONE", Services: len(plan.Items), Category: project.Category, Team: project.Team,
		Manager: project.Manager, OwnerIdentityID: project.OwnerIdentityID, ManagerIdentityID: project.ManagerIdentityID,
		Status: plan.DerivedStatus, Progress: plan.Progress, Due: project.Due, Version: 1,
		CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt,
	}
	if err := tx.Create(&row).Error; err != nil {
		if isDuplicateKey(err) {
			return application.ReasonError{Kind: application.ErrConflict, Reason: "历史项目编号「" + project.SourceID + "」已导入，请走更正流程"}
		}
		return err
	}
	for _, item := range plan.Items {
		plannedStart, plannedEnd, err := historicalPlanWindow(item)
		if err != nil {
			return err
		}
		// 直接落在「待分配」的特殊方法项必须同时进入技术总监复核窗口，
		// 与正常建项/确认拆解同一口径，不能靠导入跳过必做复核。
		techReviewStatus := "NONE"
		if plan.Mode == domain.HistoricalModeTakeover && item.Special == "是" && item.Status == domain.ServiceItemStatusPendingAssign {
			techReviewStatus = "PENDING"
		}
		record := serviceItemRecord{
			ID: item.ID, TenantID: project.TenantID, ProjectID: project.ID, SourceServiceID: item.SourceServiceID,
			Batch: item.Batch, Site: item.Site, SiteCode: item.SiteCode, Category: item.Category,
			Requirement: item.Requirement, System: item.System, SystemLevel: item.SystemLevel,
			SystemStandard: item.SystemStandard, Special: item.Special, TestMode: item.TestMode,
			TeamLeadID: item.TeamLeadID, ProjectManagerID: item.ProjectManagerID,
			EngineerIDs: jsonValue(item.EngineerIDs), RequiredCodes: jsonValue(item.RequiredCodes),
			PlannedStart: plannedStart, PlannedEnd: plannedEnd, ConflictStatus: item.ConflictStatus,
			TechReviewStatus: techReviewStatus, ReportStatus: item.ReportStatus, Status: item.Status,
			Version: 1, StatusChangedAt: &project.CreatedAt, CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt,
		}
		if err := tx.Create(&record).Error; err != nil {
			return err
		}
	}
	// 接管类项目写一条"自此刻起接管"的审计型事件：不改业务状态，
	// 只让 workflow stream 与审计链能看到接管时点；其他档位不写业务事件。
	if plan.Mode == domain.HistoricalModeTakeover {
		payload, marshalErr := json.Marshal(map[string]any{
			"origin_kind": "IMPORTED", "batch_id": batchID, "source_id": project.SourceID,
			"declared_status": plan.DeclaredStatus, "derived_status": plan.DerivedStatus,
		})
		if marshalErr != nil {
			return marshalErr
		}
		if err := tx.Create(&deliveryEventRecord{
			ID: ulid.Make().String(), TenantID: project.TenantID, ProjectID: project.ID,
			ServiceItemID: "", EventType: application.EventHistoricalProjectImported,
			ActorUserID: historicalActor(ctx, project.OwnerIdentityID),
			Payload:     payload, CreatedAt: project.CreatedAt,
		}).Error; err != nil {
			return err
		}
		if err := advanceWorkflowRevision(tx, project.TenantID, project.ID, ""); err != nil {
			return err
		}
	}
	if err := tx.Create(&historyImportItemRecord{
		TenantID: project.TenantID, BatchID: batchID, SourceID: project.SourceID, ProjectID: project.ID,
		Mode: plan.Mode, ItemCount: len(plan.Items), DeclaredStatus: plan.DeclaredStatus,
		DerivedStatus: plan.DerivedStatus, CreatedAt: project.CreatedAt,
	}).Error; err != nil {
		return err
	}
	return saveHistoricalProjectAudit(ctx, tx, project, plan)
}

// historicalPlanWindow 解析服务项计划起止日期。
// 参数：item 为导入服务项。
// 返回值：起止时间与解析错误；空值返回 nil。
func historicalPlanWindow(item domain.ServiceItem) (*time.Time, *time.Time, error) {
	parse := func(value string) (*time.Time, error) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return nil, nil
		}
		parsed, err := time.Parse("2006-01-02", trimmed)
		if err != nil {
			return nil, err
		}
		return &parsed, nil
	}
	start, err := parse(item.PlannedStart)
	if err != nil {
		return nil, nil, err
	}
	end, err := parse(item.PlannedEnd)
	if err != nil {
		return nil, nil, err
	}
	return start, end, nil
}

// saveHistoricalProjectAudit 将历史导入审计意图与项目一起提交。
// 参数：ctx 为请求审计上下文，tx 为业务事务，project 为导入项目，plan 为导入计划。
// 返回值：审计落库失败时返回错误并回滚整批。
func saveHistoricalProjectAudit(ctx context.Context, tx *gorm.DB, project domain.Project, plan domain.HistoricalProjectPlan) error {
	meta := auditctx.FromContext(ctx)
	actor := firstValue(meta.ActorID, project.OwnerIdentityID)
	return tx.Create(&auditOutboxRecord{
		ID: ulid.Make().String(), TenantID: project.TenantID, EventID: ulid.Make().String(),
		ActorID: actorPointer(actor), ActorType: "USER", Action: "PROJECT_MANAGEMENT:HISTORICAL_PROJECT_IMPORTED",
		ResourceType: "project", ResourceID: project.ID,
		RequestID: auditRequestID(meta.RequestID), LoginIP: auditIPBytes(meta.LoginIP),
		ClientIP: auditIPBytes(meta.ClientIP), IPSource: auditIPSource(meta.IPSource),
		Result: "SUCCESS", DeliveryStatus: "pending", NextAttemptAt: project.CreatedAt, CreatedAt: project.CreatedAt,
	}).Error
}

// ListHistoricalImportBatches 返回当前租户的导入批次（稳定分页，新建在前）。
// 参数：ctx 为请求，tenant 为租户，limit 为每页条数，offset 为偏移，filter 为数据范围。
// 返回值：调用者数据范围内的批次摘要与总数；非全范围主体只看到自身范围内项目所属的批次。
func (r *Repository) ListHistoricalImportBatches(ctx context.Context, tenant string, limit, offset int, filter platform.ScopeFilter) ([]application.HistoricalImportBatchSummary, int64, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	base := r.db.WithContext(ctx).Model(&historyImportBatchRecord{}).Where("tenant_id = ?", tenant)
	if !filter.AllowAll {
		scoped := applyProjectScope(r.db.WithContext(ctx).Model(&projectRecord{}).Select("id"), filter, "pm_project")
		base = base.Where("EXISTS (SELECT 1 FROM pm_history_import_item hi WHERE hi.tenant_id = pm_history_import_batch.tenant_id AND hi.batch_id = pm_history_import_batch.id AND hi.project_id IN (?))", scoped)
	}
	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows := make([]historyImportBatchRecord, 0, limit)
	// created_at 可能相同（同毫秒批量），追加 id 作为确定性次序，避免分页抖动。
	if err := base.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	out := make([]application.HistoricalImportBatchSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, application.HistoricalImportBatchSummary{
			ID: row.ID, Mode: row.Mode, SourceName: row.SourceName, Status: row.Status,
			TotalProjects: row.TotalProjects, ImportedProjects: row.ImportedProjects,
			TotalItems: row.TotalItems, CreatedAt: row.CreatedAt,
		})
	}
	return out, total, nil
}

// GetHistoricalImportBatch 返回单个批次及其项目映射。
// 参数：ctx 为请求，tenant 为租户，batchID 为批次号。
// 返回值：批次详情；不存在时返回 ErrNotFound。
func (r *Repository) GetHistoricalImportBatch(ctx context.Context, tenant, batchID string, filter platform.ScopeFilter) (application.HistoricalImportBatchDetail, error) {
	var row historyImportBatchRecord
	err := r.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenant, batchID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return application.HistoricalImportBatchDetail{}, application.ErrNotFound
	}
	if err != nil {
		return application.HistoricalImportBatchDetail{}, err
	}
	items := make([]historyImportItemRecord, 0, 16)
	itemsQuery := r.db.WithContext(ctx).Where("tenant_id = ? AND batch_id = ?", tenant, batchID)
	if !filter.AllowAll {
		// 受限范围只看到自身数据范围内的项目映射；范围内为空则按不存在处理，避免泄漏批次/项目存在性。
		scoped := applyProjectScope(r.db.WithContext(ctx).Model(&projectRecord{}).Select("id"), filter, "pm_project")
		itemsQuery = itemsQuery.Where("project_id IN (?)", scoped)
	}
	if err := itemsQuery.Order("source_id").Find(&items).Error; err != nil {
		return application.HistoricalImportBatchDetail{}, err
	}
	if !filter.AllowAll && len(items) == 0 {
		return application.HistoricalImportBatchDetail{}, application.ErrNotFound
	}
	detail := application.HistoricalImportBatchDetail{Batch: application.HistoricalImportBatchSummary{
		ID: row.ID, Mode: row.Mode, SourceName: row.SourceName, Status: row.Status,
		TotalProjects: row.TotalProjects, ImportedProjects: row.ImportedProjects,
		TotalItems: row.TotalItems, CreatedAt: row.CreatedAt,
	}}
	for _, item := range items {
		detail.Items = append(detail.Items, application.HistoricalImportItemSummary{
			SourceID: item.SourceID, ProjectID: item.ProjectID, Mode: item.Mode,
			ItemCount: item.ItemCount, DeclaredStatus: item.DeclaredStatus, DerivedStatus: item.DerivedStatus,
		})
	}
	return detail, nil
}

// auditActorID 返回审计主体标识，缺失时为空串。
// 参数：ctx 为请求审计上下文。
// 返回值：主体标识。
func auditActorID(ctx context.Context) string {
	return strings.TrimSpace(auditctx.FromContext(ctx).ActorID)
}
