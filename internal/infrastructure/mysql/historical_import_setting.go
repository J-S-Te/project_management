package mysql

import (
	"context"
	"errors"
	"time"

	"github.com/j-s-te/project-management/internal/application"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// historyImportSettingRecord 是租户级历史导入运行开关。
type historyImportSettingRecord struct {
	TenantID  string     `gorm:"column:tenant_id;primaryKey;size:64"`
	Enabled   bool       `gorm:"column:enabled;not null"`
	Version   uint64     `gorm:"column:version;not null"`
	UpdatedBy string     `gorm:"column:updated_by;size:64;not null"`
	UpdatedAt *time.Time `gorm:"column:updated_at"`
}

func (historyImportSettingRecord) TableName() string { return "pm_history_import_setting" }

// GetHistoricalImportSetting 读取租户的运行开关；无记录时返回零值（关闭、版本 0）。
// 参数：ctx 为请求，tenant 为租户。
// 返回值：设置与读取错误。
func (r *Repository) GetHistoricalImportSetting(ctx context.Context, tenant string) (application.HistoricalImportSetting, error) {
	var row historyImportSettingRecord
	err := r.db.WithContext(ctx).Where("tenant_id = ?", tenant).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return application.HistoricalImportSetting{}, nil
	}
	if err != nil {
		return application.HistoricalImportSetting{}, err
	}
	out := application.HistoricalImportSetting{Enabled: row.Enabled, Version: row.Version, UpdatedBy: row.UpdatedBy}
	if row.UpdatedAt != nil {
		out.UpdatedAt = *row.UpdatedAt
	}
	return out, nil
}

// SetHistoricalImportSetting 以乐观锁切换租户的历史导入运行开关。
// 参数：ctx 为请求，tenant 为租户，enabled 为目标状态，expectedVersion 为读到的版本，actor 为操作人。
// 返回值：更新后的设置；版本不匹配返回冲突。
func (r *Repository) SetHistoricalImportSetting(ctx context.Context, tenant string, enabled bool, expectedVersion uint64, actor string) (application.HistoricalImportSetting, error) {
	var out application.HistoricalImportSetting
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		var row historyImportSettingRecord
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ?", tenant).Take(&row).Error
		conflict := application.ReasonError{Kind: application.ErrConflict, Reason: "开关已被其他管理员修改，请刷新后重试"}
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if expectedVersion != 0 {
				return conflict
			}
			row = historyImportSettingRecord{TenantID: tenant, Enabled: enabled, Version: 1, UpdatedBy: actor, UpdatedAt: &now}
			if createErr := tx.Create(&row).Error; createErr != nil {
				if isDuplicateKey(createErr) {
					return conflict
				}
				return createErr
			}
		case err != nil:
			return err
		default:
			if row.Version != expectedVersion {
				return conflict
			}
			row.Enabled = enabled
			row.Version = expectedVersion + 1
			row.UpdatedBy = actor
			row.UpdatedAt = &now
			if updateErr := tx.Model(&historyImportSettingRecord{}).Where("tenant_id = ? AND version = ?", tenant, expectedVersion).
				Updates(map[string]any{"enabled": enabled, "version": expectedVersion + 1, "updated_by": actor, "updated_at": now}).Error; updateErr != nil {
				return updateErr
			}
		}
		out = application.HistoricalImportSetting{Enabled: row.Enabled, Version: row.Version, UpdatedBy: row.UpdatedBy, UpdatedAt: now}
		return nil
	})
	if err != nil {
		return application.HistoricalImportSetting{}, err
	}
	return out, nil
}
