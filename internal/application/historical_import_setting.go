package application

import (
	"context"
	"strings"
	"time"

	"github.com/j-s-te/project-management/internal/platform"
)

// HistoricalImportSetting 是租户级历史项目导入运行开关。
// Enabled 由超级管理员切换；CapabilityEnabled 是部署能力位（环境变量）。
type HistoricalImportSetting struct {
	Enabled           bool      `json:"enabled"`
	Version           uint64    `json:"version"`
	UpdatedBy         string    `json:"updated_by"`
	UpdatedAt         time.Time `json:"updated_at,omitempty"`
	CapabilityEnabled bool      `json:"capability_enabled"`
}

// historicalImportSettingStore 是租户运行开关的持久化接口。
type historicalImportSettingStore interface {
	GetHistoricalImportSetting(context.Context, string) (HistoricalImportSetting, error)
	SetHistoricalImportSetting(context.Context, string, bool, uint64, string) (HistoricalImportSetting, error)
}

// isProjectSuperAdmin 判断主体是否为项目管理超级管理员（admin 角色）。
// 参数：p 为已认证主体。
// 返回值：具备 admin 角色返回 true。
func isProjectSuperAdmin(p platform.Principal) bool {
	for _, role := range p.Roles {
		if strings.TrimSpace(role) == "admin" {
			return true
		}
	}
	return false
}

// GetHistoricalImportSetting 读取租户的历史导入运行开关（仅项目超级管理员）。
// 参数：ctx 为请求，p 为已认证主体。
// 返回值：设置、能力位状态；非 admin 返回 ErrForbidden。
func (s *Service) GetHistoricalImportSetting(ctx context.Context, p platform.Principal) (HistoricalImportSetting, error) {
	if !isProjectSuperAdmin(p) {
		return HistoricalImportSetting{}, ErrForbidden
	}
	store, ok := s.Repo.(historicalImportSettingStore)
	if !ok {
		return HistoricalImportSetting{}, ErrForbidden
	}
	setting, err := store.GetHistoricalImportSetting(ctx, p.TenantID)
	if err != nil {
		return HistoricalImportSetting{}, err
	}
	setting.CapabilityEnabled = s.HistoricalImportEnabled
	return setting, nil
}

// SetHistoricalImportSetting 由超级管理员切换租户的历史导入运行开关。
// 参数：ctx 为请求，p 为已认证主体，enabled 为目标状态，expectedVersion 为读到的版本。
// 返回值：更新后的设置；能力位关闭、版本冲突或非 admin 均返回错误。
func (s *Service) SetHistoricalImportSetting(ctx context.Context, p platform.Principal, enabled bool, expectedVersion uint64) (HistoricalImportSetting, error) {
	if !isProjectSuperAdmin(p) {
		return HistoricalImportSetting{}, ErrForbidden
	}
	if !s.HistoricalImportEnabled {
		return HistoricalImportSetting{}, PreconditionError("历史项目导入能力未开启（需部署配置 PROJECT_HISTORICAL_IMPORT_ENABLED=true）")
	}
	store, ok := s.Repo.(historicalImportSettingStore)
	if !ok {
		return HistoricalImportSetting{}, ErrForbidden
	}
	setting, err := store.SetHistoricalImportSetting(ctx, p.TenantID, enabled, expectedVersion, p.UserID)
	if err != nil {
		return HistoricalImportSetting{}, err
	}
	setting.CapabilityEnabled = s.HistoricalImportEnabled
	return setting, nil
}

// HistoricalImportRuntimeEnabled 返回租户运行开关状态（供能力位接口与导入校验共用）。
// 参数：ctx 为请求，tenant 为租户。
// 返回值：能力位关闭或读取失败时按关闭处理（失败关闭）。
func (s *Service) HistoricalImportRuntimeEnabled(ctx context.Context, tenant string) bool {
	if !s.HistoricalImportEnabled {
		return false
	}
	store, ok := s.Repo.(historicalImportSettingStore)
	if !ok {
		// 仓储未提供开关存储（只读/测试替身）时回退到能力位语义。
		return true
	}
	setting, err := store.GetHistoricalImportSetting(ctx, tenant)
	if err != nil {
		return false
	}
	return setting.Enabled
}
