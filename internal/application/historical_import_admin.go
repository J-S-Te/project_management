package application

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
)

// HistoricalProjectRevisionInput 是历史项目的更正输入：
// 只允许修改描述性字段，生命周期相关字段（状态、服务项、合同）不得借此改写。
type HistoricalProjectRevisionInput struct {
	Name            string `json:"name"`
	Customer        string `json:"customer"`
	Due             string `json:"due"`
	Team            string `json:"team"`
	Category        string `json:"category"`
	ExpectedVersion uint64 `json:"expected_version"`
}

// HistoricalImportRevertResult 是一次批次撤销的结果统计。
type HistoricalImportRevertResult struct {
	BatchID          string `json:"batch_id"`
	RevertedProjects int    `json:"reverted_projects"`
	RevertedItems    int    `json:"reverted_items"`
}

// historicalImportAdminRepository 提供历史导入的撤销与更正写入。
type historicalImportAdminRepository interface {
	RevertHistoricalImportBatch(context.Context, string, string, string, platform.ScopeFilter) (HistoricalImportRevertResult, error)
	ReviseHistoricalProject(context.Context, string, string, HistoricalProjectRevisionInput, string, platform.ScopeFilter) (domain.Project, error)
}

// historicalBatchIDPattern 限定批次号字符集（批次号为 ULID），避免控制字符进入审计路由。
var historicalBatchIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// RevertHistoricalImportBatch 撤销一次历史导入批次。
// 参数：ctx 为请求，p 为真实主体，batchID 为批次号。
// 返回值：撤销统计；批次已撤销、或项目已有后续业务记录时返回冲突。
func (s *Service) RevertHistoricalImportBatch(ctx context.Context, p platform.Principal, batchID string) (HistoricalImportRevertResult, error) {
	if !s.HistoricalImportEnabled {
		return HistoricalImportRevertResult{}, PreconditionError("历史项目导入未启用")
	}
	if !s.HistoricalImportRuntimeEnabled(ctx, p.TenantID) {
		return HistoricalImportRevertResult{}, PreconditionError("历史项目导入未开启，请超级管理员在项目管理页开启")
	}
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return HistoricalImportRevertResult{}, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return HistoricalImportRevertResult{}, err
	}
	trimmed := strings.TrimSpace(batchID)
	if !historicalBatchIDPattern.MatchString(trimmed) {
		return HistoricalImportRevertResult{}, ValidationError("批次号不合法")
	}
	repo, ok := s.Repo.(historicalImportAdminRepository)
	if !ok {
		return HistoricalImportRevertResult{}, fmt.Errorf("historical import admin repository unavailable")
	}
	return repo.RevertHistoricalImportBatch(ctx, p.TenantID, trimmed, p.IdentityID, filter)
}

// ReviseHistoricalProject 更正一个历史项目的描述性字段。
// 参数：ctx 为请求，p 为真实主体，sourceID 为外部历史项目编号，input 为更正内容。
// 返回值：更新后的项目；版本不匹配返回冲突，内容非法返回校验错误。
func (s *Service) ReviseHistoricalProject(ctx context.Context, p platform.Principal, sourceID string, input HistoricalProjectRevisionInput) (domain.Project, error) {
	if !s.HistoricalImportEnabled {
		return domain.Project{}, PreconditionError("历史项目导入未启用")
	}
	if !s.HistoricalImportRuntimeEnabled(ctx, p.TenantID) {
		return domain.Project{}, PreconditionError("历史项目导入未开启，请超级管理员在项目管理页开启")
	}
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return domain.Project{}, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return domain.Project{}, err
	}
	trimmed := strings.TrimSpace(sourceID)
	if !domain.ValidHistoricalSourceID(trimmed) {
		return domain.Project{}, ValidationError("历史项目编号不合法")
	}
	if input.ExpectedVersion == 0 {
		return domain.Project{}, ValidationError("更正历史项目必须携带期望版本")
	}
	name, customer := strings.TrimSpace(input.Name), strings.TrimSpace(input.Customer)
	if name == "" || len([]rune(name)) > 255 {
		return domain.Project{}, ValidationError("项目名称必填且不超过 255 个字符")
	}
	if customer == "" || len([]rune(customer)) > 255 {
		return domain.Project{}, ValidationError("委托单位必填且不超过 255 个字符")
	}
	for _, field := range []struct {
		value string
		max   int
		label string
	}{
		{strings.TrimSpace(input.Due), 64, "项目期限"},
		{strings.TrimSpace(input.Team), 128, "团队"},
		{strings.TrimSpace(input.Category), 255, "检测类别"},
	} {
		if len([]rune(field.value)) > field.max {
			return domain.Project{}, ValidationError(fmt.Sprintf("%s 不超过 %d 个字符", field.label, field.max))
		}
	}
	repo, ok := s.Repo.(historicalImportAdminRepository)
	if !ok {
		return domain.Project{}, fmt.Errorf("historical import admin repository unavailable")
	}
	normalized := HistoricalProjectRevisionInput{
		Name: name, Customer: customer,
		Due: strings.TrimSpace(input.Due), Team: strings.TrimSpace(input.Team),
		Category: strings.TrimSpace(input.Category), ExpectedVersion: input.ExpectedVersion,
	}
	return repo.ReviseHistoricalProject(ctx, p.TenantID, trimmed, normalized, p.IdentityID, filter)
}
