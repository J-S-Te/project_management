package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/j-s-te/project-management/internal/businessclock"
	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
	"github.com/oklog/ulid/v2"
)

// ImportOperationHistoricalProject 是历史项目导入的幂等操作类型。
// 它参与请求指纹与台账登记，避免与其他三类导入误用同一个 Idempotency-Key 时互相重放。
const ImportOperationHistoricalProject = "HISTORICAL_PROJECT_IMPORT"

// HistoricalImportPermission 是历史项目导入的独立权限码。
// 该动作影响面远大于常规建项（可批量写入已完结/进行中项目），因此不沿用 project.create。
const HistoricalImportPermission = "project.history.import"

// MaxHistoricalItemsPerBatch 限制单批服务项总数：整批在单个事务内写入，
// 上限用于约束事务体量与锁持有时间，超出请拆批。
const MaxHistoricalItemsPerBatch = 3000

// HistoricalImportBatch 是一次导入提交的批次元数据。
type HistoricalImportBatch struct {
	ID            string
	SourceName    string
	ContentSHA256 string
	TotalItems    int
}

// HistoricalImportPreviewRow 是预览中的单个项目结论。
type HistoricalImportPreviewRow struct {
	RowNo          int      `json:"row_no"`
	SourceID       string   `json:"source_id"`
	Name           string   `json:"name"`
	Mode           string   `json:"mode"`
	DeclaredStatus string   `json:"declared_status,omitempty"`
	DerivedStatus  string   `json:"derived_status,omitempty"`
	ReportStage    string   `json:"report_stage,omitempty"`
	ItemCount      int      `json:"item_count"`
	Status         string   `json:"status"`
	Warnings       []string `json:"warnings,omitempty"`
	Errors         []string `json:"errors,omitempty"`
}

// HistoricalImportPreview 是只读预检结果。
type HistoricalImportPreview struct {
	Total   int                          `json:"total"`
	Valid   int                          `json:"valid"`
	Invalid int                          `json:"invalid"`
	Rows    []HistoricalImportPreviewRow `json:"rows"`
}

// historicalCategoryReader 读取启用中的检测类别目录。
type historicalCategoryReader interface {
	ListDetectionCategories(context.Context, string) ([]domain.DetectionCategory, error)
}

// historicalSourceLookup 查询已导入的历史项目编号，用于幂等提示。
type historicalSourceLookup interface {
	HistoricalProjectIDs(context.Context, string, []string) (map[string]string, error)
}

// historicalCapabilityReader 读取人员能力档案：接管类项目的人员必须已有有效档案，
// 否则导入后第一次能力校验就会被拒绝。
type historicalCapabilityReader interface {
	ListCapabilities(context.Context, string, string) ([]domain.Capability, error)
}

// historicalImportOperationReader 读取幂等台账，用于在"已导入"校验前判定重放/冲突。
type historicalImportOperationReader interface {
	ReadImportOperation(context.Context, string, string) (ImportOperation, bool, error)
}

// historicalImportStore 在一个事务内写入整批历史项目并登记幂等台账。
type historicalImportStore interface {
	RunHistoricalImport(context.Context, ImportOperation, HistoricalImportBatch, []domain.HistoricalProjectPlan) (ImportConfirmationResult, error)
}

// PreviewHistoricalImport 校验整批历史项目，只读、不写库。
// 参数：ctx 为请求，p 为真实用户主体，inputs 为整批导入输入。
// 返回值：逐项目结论与统计；未启用、越权或参数非法时返回错误。
func (s *Service) PreviewHistoricalImport(ctx context.Context, p platform.Principal, inputs []domain.HistoricalProjectInput) (HistoricalImportPreview, error) {
	_, preview, err := s.validateHistoricalImport(ctx, p, inputs)
	return preview, err
}

// ImportHistoricalImport 确认导入整批历史项目。
// 参数：ctx 为请求，p 为真实用户主体，idempotencyKey 为客户端幂等键，contentSHA256 为文件指纹，inputs 为整批输入。
// 返回值：导入结果；任一行校验失败整批不落库（422），同键重放返回首次结果。
func (s *Service) ImportHistoricalImport(ctx context.Context, p platform.Principal, idempotencyKey, contentSHA256 string, inputs []domain.HistoricalProjectInput) (ImportConfirmationResult, error) {
	if !s.HistoricalImportEnabled {
		return ImportConfirmationResult{}, PreconditionError("历史项目导入未启用")
	}
	key, err := NormalizeImportIdempotencyKey(idempotencyKey)
	if err != nil {
		return ImportConfirmationResult{}, err
	}
	requestHash := ImportRequestHash(ImportOperationHistoricalProject, contentSHA256, "", nil)
	// 幂等先于"已导入"校验：否则成功导入后的同键重试会在到达回放前被行级
	// "该历史项目已导入" 422 拒绝，回放语义失效；同时这里必须比对操作类型与
	// 请求摘要，不同内容/类型的同键请求返回冲突，绝不能回放他人结果。
	if reader, ok := s.Repo.(historicalImportOperationReader); ok {
		existing, found, readErr := reader.ReadImportOperation(ctx, p.TenantID, key)
		if readErr != nil {
			return ImportConfirmationResult{}, readErr
		}
		if found {
			if existing.OperationType != ImportOperationHistoricalProject || existing.RequestHash != requestHash {
				return ImportConfirmationResult{}, IdempotencyConflictError("该 Idempotency-Key 已用于另一份导入内容，请重新预检后再确认")
			}
			var replayed ImportConfirmationResult
			if strings.TrimSpace(existing.ResponseJSON) != "" {
				if unmarshalErr := json.Unmarshal([]byte(existing.ResponseJSON), &replayed); unmarshalErr != nil {
					return ImportConfirmationResult{}, fmt.Errorf("historical import replay response unavailable: %w", unmarshalErr)
				}
			}
			return replayed, nil
		}
	}
	plans, preview, err := s.validateHistoricalImport(ctx, p, inputs)
	if err != nil {
		return ImportConfirmationResult{}, err
	}
	if preview.Invalid > 0 {
		reasons := make([]string, 0, len(preview.Rows))
		for _, row := range preview.Rows {
			if len(row.Errors) == 0 {
				continue
			}
			reasons = append(reasons, fmt.Sprintf("第 %d 行：%s", row.RowNo, strings.Join(row.Errors, "；")))
		}
		return ImportConfirmationResult{}, ValidationError(strings.Join(reasons, " / "))
	}
	store, ok := s.Repo.(historicalImportStore)
	if !ok {
		return ImportConfirmationResult{}, fmt.Errorf("historical import store unavailable")
	}
	op := ImportOperation{
		ID:             ulid.Make().String(),
		TenantID:       p.TenantID,
		IdempotencyKey: key,
		OperationType:  ImportOperationHistoricalProject,
		RequestHash:    requestHash,
		CreatedAt:      time.Now().UTC(),
	}
	plans, err = s.assignHistoricalProjectIdentity(plans, p.TenantID, firstNonEmpty(p.IdentityID, p.UserID))
	if err != nil {
		return ImportConfirmationResult{}, err
	}
	batch := HistoricalImportBatch{
		ID:            ulid.Make().String(),
		SourceName:    strings.TrimSpace("历史项目导入"),
		ContentSHA256: strings.TrimSpace(contentSHA256),
		TotalItems:    previewTotalItems(plans),
	}
	return store.RunHistoricalImport(ctx, op, batch, plans)
}

// validateHistoricalImport 执行整批校验并构造落库计划。
// 参数：ctx 为请求，p 为真实用户主体，inputs 为整批输入。
// 返回值：通过校验的计划、预览结果、调用级错误；行级问题进入预览而不返回错误。
func (s *Service) validateHistoricalImport(ctx context.Context, p platform.Principal, inputs []domain.HistoricalProjectInput) ([]domain.HistoricalProjectPlan, HistoricalImportPreview, error) {
	preview := HistoricalImportPreview{Rows: make([]HistoricalImportPreviewRow, 0, len(inputs))}
	if !s.HistoricalImportEnabled {
		return nil, preview, PreconditionError("历史项目导入未启用")
	}
	if !s.HistoricalImportRuntimeEnabled(ctx, p.TenantID) {
		return nil, preview, PreconditionError("历史项目导入未开启，请超级管理员在项目管理页开启")
	}
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return nil, preview, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return nil, preview, err
	}
	if len(inputs) == 0 || len(inputs) > domain.MaxHistoricalProjects {
		return nil, preview, ValidationError(fmt.Sprintf("每次导入需要 1 至 %d 个历史项目", domain.MaxHistoricalProjects))
	}
	totalItems := 0
	for _, input := range inputs {
		totalItems += len(input.Items)
	}
	if totalItems > MaxHistoricalItemsPerBatch {
		return nil, preview, ValidationError(fmt.Sprintf("单批服务项总数不能超过 %d，请拆分导入", MaxHistoricalItemsPerBatch))
	}
	// 导入方式允许填中文，先归一为内部代码，再参与接管能力校验与领域校验。
	inputs = normalizeHistoricalInputModes(inputs)
	reader, ok := s.Repo.(historicalCategoryReader)
	if !ok {
		return nil, preview, PreconditionError("检测类别目录不可用")
	}
	catalog, err := reader.ListDetectionCategories(ctx, p.TenantID)
	if err != nil {
		return nil, preview, err
	}
	enabled := make(map[string]struct{}, len(catalog))
	categories := make(map[string]domain.DetectionCategory, len(catalog))
	for _, entry := range catalog {
		if !entry.Enabled {
			continue
		}
		enabled[strings.TrimSpace(entry.Category)] = struct{}{}
		categories[strings.TrimSpace(entry.Category)] = entry
	}
	categoryEnabled := func(category string) bool {
		_, ok := enabled[strings.TrimSpace(category)]
		return ok
	}
	capabilityIDs, err := s.historicalPersonnelCapabilities(ctx, p.TenantID, inputs)
	if err != nil {
		return nil, preview, err
	}
	// 组织目录与人员目录的解析器：本次整批校验共享组织目录快照与姓名查询缓存，
	// 避免逐行/逐人重复调用平台目录。
	organizationCatalog := newHistoricalOrganizationCatalog(s.OrganizationDirectory)
	organizationCatalog.load(ctx)
	personnelResolver := newHistoricalPersonnelNameResolver(s.Personnel)

	sourceIDs := make([]string, 0, len(inputs))
	seen := make(map[string]int, len(inputs))
	duplicate := make(map[int]struct{}, 2)
	for index, input := range inputs {
		sourceID := strings.TrimSpace(input.SourceID)
		if sourceID == "" {
			continue
		}
		if first, ok := seen[sourceID]; ok {
			duplicate[index+1] = struct{}{}
			duplicate[first] = struct{}{}
			continue
		}
		seen[sourceID] = index + 1
		sourceIDs = append(sourceIDs, sourceID)
	}
	existing := map[string]string{}
	if lookup, ok := s.Repo.(historicalSourceLookup); ok && len(sourceIDs) > 0 {
		existing, err = lookup.HistoricalProjectIDs(ctx, p.TenantID, sourceIDs)
		if err != nil {
			return nil, preview, err
		}
	}

	today := businessclock.CalendarDay(time.Now())
	// 冻结状态按人员全局去重缓存：同一人员出现在多个项目/服务项时只查一次，
	// 避免 3000 服务项 × N 人的 N+1 查询放大；只对当前无错行执行。
	freezeChecked := make(map[string]bool)
	freezeBlocked := make(map[string]bool)
	plans := make([]domain.HistoricalProjectPlan, 0, len(inputs))
	for index, input := range inputs {
		rowNo := index + 1
		row := HistoricalImportPreviewRow{
			RowNo: rowNo, SourceID: strings.TrimSpace(input.SourceID), Name: strings.TrimSpace(input.Name),
			Mode: input.Mode, ItemCount: len(input.Items),
		}

		// 解析层归一：人员姓名/组织名称先换成内部标识，再走既有校验。
		// 解析失败只记录到当前行 Errors，不返回调用级错误中断整批预览。
		normalized := input
		ownerOrgFailed := false
		if resolved, issue := personnelResolver.resolveIdentity(ctx, normalized.ManagerIdentityID); issue != "" {
			row.Errors = appendHistoricalImportError(row.Errors, "项目经理："+issue)
			normalized.ManagerIdentityID = ""
		} else {
			normalized.ManagerIdentityID = resolved
		}
		if resolved, issue := organizationCatalog.resolve(ctx, normalized.OwnerOrgID); issue != "" {
			row.Errors = appendHistoricalImportError(row.Errors, issue)
			ownerOrgFailed = true
		} else {
			normalized.OwnerOrgID = resolved
		}
		normalizedItems := make([]domain.HistoricalServiceItemInput, len(input.Items))
		for itemIndex, rawItem := range input.Items {
			item := rawItem
			itemNo := itemIndex + 1
			if resolved, issue := personnelResolver.resolveIdentity(ctx, item.TeamLeadID); issue != "" {
				row.Errors = appendHistoricalImportError(row.Errors, fmt.Sprintf("第 %d 个服务项：团队负责人：%s", itemNo, issue))
				item.TeamLeadID = ""
			} else {
				item.TeamLeadID = resolved
			}
			if resolved, issue := personnelResolver.resolveIdentity(ctx, item.ProjectManagerID); issue != "" {
				row.Errors = appendHistoricalImportError(row.Errors, fmt.Sprintf("第 %d 个服务项：项目经理：%s", itemNo, issue))
				item.ProjectManagerID = ""
			} else {
				item.ProjectManagerID = resolved
			}
			var engineers []string
			if len(item.EngineerIDs) > 0 {
				engineers = make([]string, 0, len(item.EngineerIDs))
			}
			for _, rawEngineer := range item.EngineerIDs {
				resolved, issue := personnelResolver.resolveIdentity(ctx, rawEngineer)
				if issue != "" {
					row.Errors = appendHistoricalImportError(row.Errors, fmt.Sprintf("第 %d 个服务项：工程师：%s", itemNo, issue))
					continue
				}
				if resolved != "" {
					engineers = append(engineers, resolved)
				}
			}
			item.EngineerIDs = engineers
			normalizedItems[itemIndex] = item
		}
		normalized.Items = normalizedItems
		input = normalized
		if _, dup := duplicate[rowNo]; dup {
			row.Errors = append(row.Errors, "同一文件内历史项目编号重复")
		}
		if _, ok := existing[row.SourceID]; ok && row.SourceID != "" {
			// 不回显内部项目 ID：受限范围主体不应通过预览枚举同租户其他项目的存在与编号。
			row.Errors = append(row.Errors, "该历史项目编号已存在，如需补录请走更正流程")
		}
		if !filter.AllowAll && !ownerOrgFailed {
			// 与原生建项同口径：非全范围主体必须给出属于自身组织范围的负责组织；
			// 仅按 OrganizationIDs 判定，避免 SELF/PROJECT-only 范围被整体跳过。
			org := strings.TrimSpace(input.OwnerOrgID)
			if org == "" || !containsString(filter.OrganizationIDs, org) {
				row.Errors = append(row.Errors, "所属组织不在当前账号的数据范围内")
			}
		}
		plan, problems, warnings := domain.ValidateHistoricalProjectInput(input, categoryEnabled, today)
		row.Errors = append(row.Errors, problems...)
		row.Warnings = append(row.Warnings, warnings...)
		if !ownerOrgFailed && organizationCatalog.complete() {
			if org := strings.TrimSpace(input.OwnerOrgID); org != "" {
				if status, ok := organizationCatalog.status(org); !ok {
					row.Warnings = append(row.Warnings, fmt.Sprintf("负责组织 %s 不在组织目录中（可能已不存在或被删除），请核对", org))
				} else if status != "ACTIVE" {
					row.Warnings = append(row.Warnings, fmt.Sprintf("负责组织 %s 当前状态为 %s（可能已停用或撤销）", org, status))
				}
			}
		}
		if row.Mode != domain.HistoricalModeTerminated {
			for _, item := range plan.Items {
				if item.Status == domain.ProjectStatusTerminated {
					row.Warnings = append(row.Warnings, "包含已终止服务项，导入后该项目计入风险项目")
					break
				}
			}
		}
		for _, item := range plan.Items {
			if item.ReportStatus == domain.ReportPhaseArchived {
				row.Warnings = append(row.Warnings, "报告状态为已归档，但历史导入不包含报告文件，系统内无文件可下载")
				break
			}
		}
		if strings.EqualFold(row.Mode, domain.HistoricalModeTakeover) {
			// 接管项目可继续推进：检测方法/体系标准/必检能力码必须与检测类别基线一致，
			// 否则 CSV 可清空必检码或绕过必做渗透测试，使不合格工程师被指派。
			row.Errors = append(row.Errors, historicalTakeoverBaselineProblems(plan, categories)...)
			personnel := historicalPersonnelIDs(input.Items)
			for _, id := range personnel {
				if _, ok := capabilityIDs[id]; !ok {
					row.Errors = append(row.Errors, fmt.Sprintf("人员 %s 没有有效的能力档案，接管后无法通过能力校验", id))
				}
			}
			if len(row.Errors) == 0 {
				for _, id := range personnel {
					if !freezeChecked[id] {
						freezeChecked[id] = true
						if freezeErr := s.ensurePersonnelNotFrozen(ctx, p.TenantID, id); freezeErr != nil {
							if !errors.Is(freezeErr, ErrManagerFrozenByHandover) {
								return nil, preview, freezeErr
							}
							freezeBlocked[id] = true
						}
					}
					if freezeBlocked[id] {
						row.Errors = append(row.Errors, fmt.Sprintf("人员 %s 处于交接冻结中，不能承接历史项目", id))
						break
					}
				}
			}
		}
		if len(row.Errors) == 0 {
			row.Status = "READY"
			row.DeclaredStatus = plan.DeclaredStatus
			row.DerivedStatus = plan.DerivedStatus
			row.ReportStage = plan.ReportStage
			plans = append(plans, plan)
			preview.Valid++
		} else {
			row.Status = "INVALID"
			preview.Invalid++
		}
		preview.Rows = append(preview.Rows, row)
	}
	preview.Total = len(preview.Rows)
	return plans, preview, nil
}

// assignHistoricalProjectIdentity 为通过校验的计划分配系统编号、租户归属与时间戳。
// 参数：plans 为已通过校验的计划，tenantID 为调用主体租户，ownerIdentityID 为归属身份。
// 返回值：补齐编号与归属的计划；分配失败返回错误。
// 注意：租户归属必须在这里显式写入——领域校验只产出业务字段，不含租户上下文；
// 漏设会让整批项目/服务项/事件/审计落到空租户（跨租户 source_id 命名空间共享）。
func (s *Service) assignHistoricalProjectIdentity(plans []domain.HistoricalProjectPlan, tenantID, ownerIdentityID string) ([]domain.HistoricalProjectPlan, error) {
	now := time.Now().UTC()
	for index := range plans {
		project := &plans[index].Project
		project.TenantID = tenantID
		project.OwnerIdentityID = ownerIdentityID
		project.ID = projectID(now)
		project.CreatedAt, project.UpdatedAt = now, now
		for itemIndex := range plans[index].Items {
			item := &plans[index].Items[itemIndex]
			item.ProjectID = project.ID
			item.ID = fmt.Sprintf("SI-%s-%03d", strings.TrimPrefix(project.ID, "PJ-"), itemIndex+1)
			plans[index].Items[itemIndex] = *item
		}
	}
	return plans, nil
}

// previewTotalItems 汇总计划中的服务项数量。
// 参数：plans 为导入计划。
// 返回值：服务项总数。
func previewTotalItems(plans []domain.HistoricalProjectPlan) int {
	total := 0
	for _, plan := range plans {
		total += len(plan.Items)
	}
	return total
}

// HistoricalImportBatchSummary 是导入批次摘要。
type HistoricalImportBatchSummary struct {
	ID               string    `json:"id"`
	Mode             string    `json:"mode"`
	SourceName       string    `json:"source_name"`
	Status           string    `json:"status"`
	TotalProjects    int       `json:"total_projects"`
	ImportedProjects int       `json:"imported_projects"`
	TotalItems       int       `json:"total_items"`
	CreatedAt        time.Time `json:"created_at"`
}

// HistoricalImportItemSummary 是批次内的项目映射。
type HistoricalImportItemSummary struct {
	SourceID       string `json:"source_id"`
	ProjectID      string `json:"project_id"`
	Mode           string `json:"mode"`
	ItemCount      int    `json:"item_count"`
	DeclaredStatus string `json:"declared_status,omitempty"`
	DerivedStatus  string `json:"derived_status,omitempty"`
}

// HistoricalImportBatchDetail 是批次详情。
type HistoricalImportBatchDetail struct {
	Batch HistoricalImportBatchSummary  `json:"batch"`
	Items []HistoricalImportItemSummary `json:"items"`
}

// historicalImportBatchReader 读取导入批次台账。
type historicalImportBatchReader interface {
	ListHistoricalImportBatches(context.Context, string, int, int, platform.ScopeFilter) ([]HistoricalImportBatchSummary, int64, error)
	GetHistoricalImportBatch(context.Context, string, string, platform.ScopeFilter) (HistoricalImportBatchDetail, error)
}

// HistoricalImportBatchPage 是历史导入批次的确定性分页结果。
type HistoricalImportBatchPage struct {
	Items    []HistoricalImportBatchSummary `json:"items"`
	Total    int64                          `json:"total"`
	Page     int                            `json:"page"`
	PageSize int                            `json:"page_size"`
}

// ListHistoricalImportBatches 返回当前租户的历史导入批次（分页）。
// 参数：ctx 为请求，p 为主体，page 为页码（从 1 开始），pageSize 为每页条数。
// 返回值：批次摘要分页；越权或依赖不可用时返回错误。
func (s *Service) ListHistoricalImportBatches(ctx context.Context, p platform.Principal, page, pageSize int) (HistoricalImportBatchPage, error) {
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return HistoricalImportBatchPage{}, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return HistoricalImportBatchPage{}, err
	}
	reader, ok := s.Repo.(historicalImportBatchReader)
	if !ok {
		return HistoricalImportBatchPage{}, fmt.Errorf("historical import batch reader unavailable")
	}
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	items, total, err := reader.ListHistoricalImportBatches(ctx, p.TenantID, pageSize, (page-1)*pageSize, filter)
	if err != nil {
		return HistoricalImportBatchPage{}, err
	}
	return HistoricalImportBatchPage{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// GetHistoricalImportBatch 返回单个批次及其项目映射。
// 参数：ctx 为请求，p 为主体，batchID 为批次号。
// 返回值：批次详情；越权、参数非法或不存在时返回错误。
func (s *Service) GetHistoricalImportBatch(ctx context.Context, p platform.Principal, batchID string) (HistoricalImportBatchDetail, error) {
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return HistoricalImportBatchDetail{}, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return HistoricalImportBatchDetail{}, err
	}
	if strings.TrimSpace(batchID) == "" || len(batchID) > 32 {
		return HistoricalImportBatchDetail{}, ValidationError("批次号不合法")
	}
	reader, ok := s.Repo.(historicalImportBatchReader)
	if !ok {
		return HistoricalImportBatchDetail{}, fmt.Errorf("historical import batch reader unavailable")
	}
	return reader.GetHistoricalImportBatch(ctx, p.TenantID, strings.TrimSpace(batchID), filter)
}

// historicalPersonnelCapabilities 载入接管类历史项目所需的人员能力档案编号集合。
// 参数：ctx 为请求，tenant 为租户，inputs 为整批输入。
// 返回值：有效档案的资源编号/用户编号集合；无接管项目时返回空集合，不读取目录。
func (s *Service) historicalPersonnelCapabilities(ctx context.Context, tenant string, inputs []domain.HistoricalProjectInput) (map[string]struct{}, error) {
	needs := false
	for _, input := range inputs {
		if strings.EqualFold(strings.TrimSpace(input.Mode), domain.HistoricalModeTakeover) && len(input.Items) > 0 {
			needs = true
			break
		}
	}
	if !needs {
		return map[string]struct{}{}, nil
	}
	reader, ok := s.Repo.(historicalCapabilityReader)
	if !ok {
		return nil, PreconditionError("人员能力档案不可用，无法校验接管人员")
	}
	known, err := reader.ListCapabilities(ctx, tenant, "PERSON")
	if err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(known))
	for _, capability := range known {
		if !strings.EqualFold(strings.TrimSpace(capability.Status), "ACTIVE") {
			continue
		}
		if id := strings.TrimSpace(capability.ResourceID); id != "" {
			out[id] = struct{}{}
		}
		if id := strings.TrimSpace(capability.UserID); id != "" {
			out[id] = struct{}{}
		}
	}
	return out, nil
}

// historicalPersonnelIDs 汇总一个项目内所有承担实施责任的人员标识。
// 参数：items 为历史服务项输入。
// 返回值：去重后的团队负责人、项目经理与工程师标识。
func historicalPersonnelIDs(items []domain.HistoricalServiceItemInput) []string {
	seen := make(map[string]struct{}, len(items)*2)
	out := make([]string, 0, len(items)*2)
	add := func(id string) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return
		}
		if _, dup := seen[trimmed]; dup {
			return
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	for _, item := range items {
		add(item.TeamLeadID)
		add(item.ProjectManagerID)
		for _, id := range item.EngineerIDs {
			add(id)
		}
	}
	return out
}

// historicalTakeoverBaselineProblems 校验接管项目的检测类别基线。
// 参数：plan 为通过领域校验的计划，categories 为租户启用类别（按类别名索引）。
// 返回值：与类别基线不一致的问题；仅用于可继续推进的 TAKEOVER 档位。
func historicalTakeoverBaselineProblems(plan domain.HistoricalProjectPlan, categories map[string]domain.DetectionCategory) []string {
	out := make([]string, 0)
	for _, item := range plan.Items {
		entry, ok := categories[strings.TrimSpace(item.Category)]
		if !ok {
			continue
		}
		if !sameHistoricalCodeSet(domain.SplitCapabilityCodes(entry.RequiredCodes), item.RequiredCodes) {
			out = append(out, fmt.Sprintf("服务项 %s 的必检能力码必须与检测类别「%s」的默认要求一致", item.SourceServiceID, entry.Category))
		}
		if strings.TrimSpace(item.SystemStandard) != strings.TrimSpace(entry.SystemStandard) {
			out = append(out, fmt.Sprintf("服务项 %s 的体系标准必须与检测类别「%s」的默认要求一致", item.SourceServiceID, entry.Category))
		}
		if entry.SpecialMethod == domain.SpecialMethodRequired && strings.ToUpper(strings.TrimSpace(item.TestMode)) != "PENETRATION" {
			out = append(out, fmt.Sprintf("检测类别「%s」要求特殊方法，服务项 %s 的检测方法必须为 PENETRATION", entry.Category, item.SourceServiceID))
		}
	}
	return out
}

// sameHistoricalCodeSet 判断两组能力码在大小写与顺序归一后是否相同。
// 参数：want 为类别基线，got 为导入值。
// 返回值：集合相同返回 true。
func sameHistoricalCodeSet(want, got []string) bool {
	normalize := func(codes []string) []string {
		out := make([]string, 0, len(codes))
		for _, code := range codes {
			if trimmed := strings.ToUpper(strings.TrimSpace(code)); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		sort.Strings(out)
		return out
	}
	want, got = normalize(want), normalize(got)
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		if want[index] != got[index] {
			return false
		}
	}
	return true
}
