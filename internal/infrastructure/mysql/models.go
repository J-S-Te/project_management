package mysql

import (
	"time"

	"gorm.io/gorm"
)

type projectRecord struct {
	SourceKind   string `gorm:"size:16;not null;default:CONTRACT"`
	SourceID     string `gorm:"size:64;not null;default:''"`
	ScopeVersion uint64 `gorm:"not null;default:0"`
	// HistoricalMode 仅历史导入来源有值，用于列表筛选与口径排除。
	HistoricalMode string `gorm:"size:16;not null;default:''"`
	ID             string `gorm:"primaryKey;size:32"`
	TenantID       string `gorm:"size:64;not null;index:idx_pm_project_tenant_status,priority:1"`
	OwnerOrgID     string `gorm:"size:64;not null;index:idx_pm_project_tenant_owner_org,priority:2"`
	Name           string `gorm:"size:255;not null"`
	Customer       string `gorm:"size:255;not null"`
	// CustomerID 是合同系统传来的客户标识（源自 CRM 客户主数据），
	// 让按客户聚合与对账不必依赖客户名称的字符串匹配。
	CustomerID        string `gorm:"size:64;not null"`
	Contract          string `gorm:"size:64;not null"`
	ContractID        string `gorm:"size:64;not null;default:''"`
	ContractVersion   string `gorm:"size:64;not null"`
	SupplementStatus  string `gorm:"size:32;not null"`
	Services          int
	Category          string `gorm:"size:255"`
	Team              string `gorm:"size:128"`
	Manager           string `gorm:"size:128"`
	OwnerIdentityID   string `gorm:"size:128;not null;index:idx_pm_project_tenant_owner_identity,priority:2"`
	ManagerIdentityID string `gorm:"size:128;not null;index:idx_pm_project_tenant_manager_identity,priority:2"`
	Status            string `gorm:"size:32;not null;index:idx_pm_project_tenant_status,priority:2"`
	Progress          int
	Due               string `gorm:"size:64"`
	CreatedAt         time.Time
	UpdatedAt         time.Time

	// Version 是项目业务版本：仅在项目自身内容变更（如拆解调整）时自增，
	// 派生状态/进度的缓存同步不计入，避免版本号因无关写入而失去信号意义。
	Version uint64 `gorm:"not null;default:1"`
}

func (projectRecord) TableName() string { return "pm_project" }

type serviceItemRecord struct {
	ID                string `gorm:"primaryKey;size:32"`
	TenantID          string `gorm:"size:64;not null;index:idx_pm_service_tenant_project,priority:1"`
	ProjectID         string `gorm:"size:32;not null;index:idx_pm_service_tenant_project,priority:2"`
	SourceServiceID   string `gorm:"type:text;not null"`
	Batch             string `gorm:"size:64"`
	Site              string `gorm:"size:255"`
	SiteCode          string `gorm:"size:64;not null;default:'';index:idx_pm_service_site_code,priority:2"`
	Category          string `gorm:"size:255"`
	Requirement       string `gorm:"type:text"`
	System            string `gorm:"size:128"`
	SystemLevel       string `gorm:"size:64"`
	SystemStandard    string `gorm:"size:128;not null;default:''"`
	Special           string `gorm:"size:16"`
	TestMode          string `gorm:"size:32;not null"`
	TeamLeadID        string `gorm:"size:64"`
	ProjectManagerID  string `gorm:"size:64"`
	EngineerIDs       []byte `gorm:"type:json"`
	EquipmentIDs      []byte `gorm:"type:json"`
	RequiredCodes     []byte `gorm:"type:json"`
	PlannedStart      *time.Time
	PlannedEnd        *time.Time
	ConflictStatus    string `gorm:"size:32;not null"`
	TechReviewStatus  string `gorm:"size:32;not null"`
	TechReviewedAt    *time.Time
	TechReviewedBy    string `gorm:"size:64;not null"`
	TechReviewComment string `gorm:"size:512;not null"`
	ReportStatus      string `gorm:"size:32;not null"`
	ReportUpdatedAt   *time.Time
	ReportUpdatedBy   string `gorm:"size:64;not null"`
	ReportRevision    uint64 `gorm:"not null;default:0"`
	ReportPreparedBy  string `gorm:"size:64;not null;default:''"`
	ReportReviewedBy  string `gorm:"size:64;not null;default:''"`
	ReportIssuedBy    string `gorm:"size:64;not null;default:''"`
	Status            string `gorm:"size:32;not null"`
	// PreparationConfirmed 是读模型别名，来源是交付事件而非服务项列。
	PreparationConfirmed *bool `gorm:"->;-:migration"`
	// StatusChangedAt 是服务项进入当前状态的时刻，SLA 的「状态停留时长」以此为准；
	// 不能用 UpdatedAt——无关字段的更新会刷新它，导致计时被意外重置。
	StatusChangedAt *time.Time
	// Version 是乐观并发版本号：每次状态变更自增，供客户端做条件更新（冲突即 409）。
	Version    uint64 `gorm:"not null;default:1"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
	UpdatedBy  string         `gorm:"size:64"`
	ArchivedAt gorm.DeletedAt `gorm:"column:archived_at"`
}

func (serviceItemRecord) TableName() string { return "pm_service_item" }

type reportRevisionRecord struct {
	ReviewRequired      bool   `gorm:"not null"`
	ID                  uint64 `gorm:"primaryKey;autoIncrement"`
	TenantID            string `gorm:"size:64;not null"`
	ServiceItemID       string `gorm:"size:32;not null"`
	SubjectType         string `gorm:"size:32;not null"`
	SubjectID           string `gorm:"size:32;not null"`
	Revision            uint64 `gorm:"not null"`
	Status              string `gorm:"size:32;not null"`
	ValidityStatus      string `gorm:"size:16;not null"`
	CorrectionRequestID string `gorm:"size:32;not null"`
	CorrectionReason    string `gorm:"size:1000;not null"`
	FileID              string `gorm:"size:64;not null"`
	FileName            string `gorm:"size:255;not null"`
	FileMIME            string `gorm:"size:128;not null"`
	FileSize            uint64 `gorm:"not null"`
	FileSHA256          string `gorm:"size:64;not null"`
	PreparedBy          string `gorm:"size:64;not null"`
	PreparedAt          *time.Time
	ReviewedBy          string `gorm:"size:64;not null"`
	ReviewedAt          *time.Time
	IssuedBy            string `gorm:"size:64;not null"`
	IssuedAt            *time.Time
	ArchivedBy          string `gorm:"size:64;not null"`
	ArchivedAt          *time.Time
	InvalidatedBy       string `gorm:"size:64;not null"`
	InvalidatedAt       *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (reportRevisionRecord) TableName() string { return "pm_report_revision" }

type penetrationWorkPackageRecord struct {
	ID                   string `gorm:"primaryKey;size:32"`
	TenantID             string `gorm:"size:64;not null"`
	ProjectID            string `gorm:"size:32;not null"`
	ParentServiceItemID  string `gorm:"size:32;not null"`
	DecisionStatus       string `gorm:"size:16;not null"`
	CustomerContact      string `gorm:"size:128;not null"`
	CommunicatedAt       *time.Time
	CommunicationSummary string `gorm:"size:2000;not null"`
	DecisionChangeReason string `gorm:"size:1000;not null"`
	PlannedStart         *time.Time
	PlannedEnd           *time.Time
	EngineerIDs          []byte `gorm:"type:json"`
	AuthDocNo            string `gorm:"size:128;not null"`
	AuthStart            *time.Time
	AuthEnd              *time.Time
	AuthScope            string `gorm:"type:text;not null"`
	TestScope            string `gorm:"type:text;not null"`
	TestWindow           string `gorm:"size:128;not null"`
	EmergencyContact     string `gorm:"size:128;not null"`
	RollbackPlan         string `gorm:"type:text;not null"`
	ExecutionStatus      string `gorm:"size:16;not null"`
	ReportStatus         string `gorm:"size:16;not null"`
	ReportRevision       uint64 `gorm:"not null"`
	Version              uint64 `gorm:"not null"`
	CreatedAt            time.Time
	UpdatedAt            time.Time
	UpdatedBy            string `gorm:"size:64;not null"`
}

func (penetrationWorkPackageRecord) TableName() string { return "pm_penetration_work_package" }

type penetrationWorkPackageEventRecord struct {
	ID             string `gorm:"primaryKey;size:32"`
	TenantID       string `gorm:"size:64;not null"`
	WorkPackageID  string `gorm:"size:32;not null"`
	EventType      string `gorm:"size:64;not null"`
	ActorUserID    string `gorm:"size:64;not null"`
	IdempotencyKey string `gorm:"size:128;not null"`
	Payload        []byte `gorm:"type:json;not null"`
	CreatedAt      time.Time
}

func (penetrationWorkPackageEventRecord) TableName() string {
	return "pm_penetration_work_package_event"
}

type evidenceFileRecord struct {
	ID            uint64 `gorm:"primaryKey;autoIncrement"`
	TenantID      string `gorm:"size:64;not null"`
	ServiceItemID string `gorm:"size:32;not null"`
	EvidenceKind  string `gorm:"size:32;not null"`
	FileID        string `gorm:"size:64;not null"`
	FileName      string `gorm:"size:255;not null"`
	FileMIME      string `gorm:"size:128;not null"`
	FileSize      uint64 `gorm:"not null"`
	FileSHA256    string `gorm:"size:64;not null"`
	CreatedBy     string `gorm:"size:64;not null"`
	CreatedAt     time.Time
}

func (evidenceFileRecord) TableName() string { return "pm_evidence_file" }

type notificationOutboxRecord struct {
	ID               uint64 `gorm:"primaryKey;autoIncrement"`
	EventID          string `gorm:"size:32;not null"`
	TenantID         string `gorm:"size:64;not null"`
	IdempotencyKey   string `gorm:"size:128;not null"`
	EventType        string `gorm:"size:64;not null"`
	AggregateType    string `gorm:"size:32;not null"`
	AggregateID      string `gorm:"size:64;not null"`
	Payload          []byte `gorm:"type:json;not null"`
	Status           string `gorm:"size:16;not null"`
	RetryCount       uint
	NextRetryAt      *time.Time
	LockedBy         string `gorm:"size:128;not null"`
	LockedUntil      *time.Time
	LastErrorSummary string `gorm:"size:1000;not null"`
	CreatedAt        time.Time
	SentAt           *time.Time
}

func (notificationOutboxRecord) TableName() string { return "pm_notification_outbox" }

// implPlanRecord 保存实施计划与渗透测试专项合规要素（授权书、白名单范围、测试时间窗、
// 应急联系人、回滚方案等），与服务项 1:1 关联，由 EventImplementationPlanned 幂等写入。
type implPlanRecord struct {
	ID                  string `gorm:"primaryKey;size:32"`
	TenantID            string `gorm:"size:64;not null"`
	ServiceItemID       string `gorm:"size:32;not null;index:idx_pm_impl_plan_item,priority:2"`
	PlannedStart        *time.Time
	PlannedEnd          *time.Time
	SitePlan            string `gorm:"type:text;not null"`
	PenetrationTestPlan string `gorm:"type:text;not null"`
	AuthDocNo           string `gorm:"size:128;not null"`
	AuthStart           *time.Time
	AuthEnd             *time.Time
	AuthScope           string `gorm:"type:text;not null"`
	TestScope           string `gorm:"type:text;not null"`
	TestWindow          string `gorm:"size:128;not null"`
	EmergencyContact    string `gorm:"size:128;not null"`
	RollbackPlan        string `gorm:"type:text;not null"`
	// Personnel 是实施计划确定的人员清单快照；Equipment 是实施准备确定的设备清单快照
	// （含使用时段）。两者都随计划行 1:1 保存，没有清单时保持 NULL，
	// 不用空字符串占位，避免向 JSON 列写入非法值。
	Personnel []byte `gorm:"type:json"`
	Equipment []byte `gorm:"type:json"`
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64;not null"`
}

func (implPlanRecord) TableName() string { return "pm_impl_plan" }

// ruleRow 是多套配置表的统一读取视图。各表只拥有自己需要的列，读取时用同一条
// SELECT 扫描进该结构，未出现在目标表中的列保持零值。
type ruleRow struct {
	ID            int64
	TenantID      string
	Kind          string
	Name          string
	Scope         string
	CheckType     string
	Threshold     string
	Trigger       string
	Target        string
	RoleCode      string
	FieldName     string
	AccessLevel   string
	Status        string
	DeadlineHours int
	RemindHours   int
	Enabled       bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
	UpdatedBy     string
}

type splitRuleRecord struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	TenantID  string `gorm:"size:64;not null;index:idx_pm_split_rule_tenant_kind,priority:1"`
	Kind      string `gorm:"size:64;not null;index:idx_pm_split_rule_tenant_kind,priority:2"`
	Name      string `gorm:"size:255;not null"`
	Scope     string `gorm:"size:255;not null"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64"`
}

func (splitRuleRecord) TableName() string { return "pm_split_rule" }

type standardRecord struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	TenantID  string `gorm:"size:64;not null;index:idx_pm_standard_tenant_kind,priority:1"`
	Kind      string `gorm:"size:64;not null;index:idx_pm_standard_tenant_kind,priority:2"`
	Name      string `gorm:"size:255;not null"`
	Scope     string `gorm:"size:255;not null"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64"`
}

func (standardRecord) TableName() string { return "pm_standard" }

// capabilityCodeRecord 是租户级资质/能力编码目录。它复用 Rule 的
// Scope=编码、CheckType=资源类型字段，但物理上独立存储，便于唯一约束与审计。
type capabilityCodeRecord struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	TenantID  string `gorm:"size:64;not null;uniqueIndex:uk_pm_capability_code_tenant_type_code,priority:1;index:idx_pm_capability_code_tenant_enabled,priority:1"`
	Kind      string `gorm:"size:64;not null"`
	Name      string `gorm:"size:255;not null"`
	Scope     string `gorm:"size:128;not null;uniqueIndex:uk_pm_capability_code_tenant_type_code,priority:3"`
	CheckType string `gorm:"size:16;not null;uniqueIndex:uk_pm_capability_code_tenant_type_code,priority:2;index:idx_pm_capability_code_tenant_enabled,priority:2"`
	Enabled   bool   `gorm:"index:idx_pm_capability_code_tenant_enabled,priority:3"`
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64"`
}

func (capabilityCodeRecord) TableName() string { return "pm_capability_code" }

type warningRuleRecord struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	TenantID  string `gorm:"size:64;not null;index:idx_pm_warning_rule_tenant_kind,priority:1"`
	Kind      string `gorm:"size:64;not null;index:idx_pm_warning_rule_tenant_kind,priority:2"`
	Name      string `gorm:"size:255;not null"`
	CheckType string `gorm:"size:64;not null"`
	Threshold string `gorm:"size:128;not null"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64"`
}

func (warningRuleRecord) TableName() string { return "pm_warning_rule" }

type automationRecord struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	TenantID  string `gorm:"size:64;not null;index:idx_pm_automation_tenant_kind,priority:1"`
	Kind      string `gorm:"size:64;not null;index:idx_pm_automation_tenant_kind,priority:2"`
	Name      string `gorm:"size:255;not null"`
	Trigger   string `gorm:"size:128;not null"`
	Target    string `gorm:"size:255;not null"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64"`
}

func (automationRecord) TableName() string { return "pm_automation" }

type fieldPermissionRecord struct {
	ID          int64  `gorm:"primaryKey;autoIncrement"`
	TenantID    string `gorm:"size:64;not null;index:idx_pm_field_permission_tenant_kind,priority:1"`
	Kind        string `gorm:"size:64;not null;index:idx_pm_field_permission_tenant_kind,priority:2"`
	Name        string `gorm:"size:255;not null"`
	RoleCode    string `gorm:"size:64;not null"`
	FieldName   string `gorm:"size:128;not null"`
	AccessLevel string `gorm:"size:32;not null"`
	Enabled     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
	UpdatedBy   string `gorm:"size:64"`
}

func (fieldPermissionRecord) TableName() string { return "pm_field_permission" }

type slaRecord struct {
	ID            int64  `gorm:"primaryKey;autoIncrement"`
	TenantID      string `gorm:"size:64;not null;index:idx_pm_sla_tenant_kind,priority:1"`
	Kind          string `gorm:"size:64;not null;index:idx_pm_sla_tenant_kind,priority:2"`
	Name          string `gorm:"size:255;not null"`
	Status        string `gorm:"size:64;not null"`
	DeadlineHours int
	RemindHours   int
	Enabled       bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
	UpdatedBy     string `gorm:"size:64"`
}

func (slaRecord) TableName() string { return "pm_sla" }

type ruleRecord struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	TenantID  string `gorm:"size:64;not null;index:idx_pm_rule_tenant_kind,priority:1"`
	Kind      string `gorm:"size:64;not null;index:idx_pm_rule_tenant_kind,priority:2"`
	Name      string `gorm:"size:255;not null"`
	Scope     string `gorm:"size:255;not null"`
	Trigger   string `gorm:"type:text"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64"`
}

func (ruleRecord) TableName() string { return "pm_rule" }

type deliveryEventRecord struct {
	ID                string  `gorm:"primaryKey;size:32"`
	TenantID          string  `gorm:"size:64;not null;index:idx_pm_event_tenant_project_time,priority:1"`
	ProjectID         string  `gorm:"size:32;not null;index:idx_pm_event_tenant_project_time,priority:2"`
	ServiceItemID     string  `gorm:"size:32;not null"`
	EventType         string  `gorm:"size:64;not null"`
	ActorUserID       string  `gorm:"size:64;not null"`
	ClientOperationID *string `gorm:"size:128"`
	CapturedAt        *time.Time
	Payload           []byte    `gorm:"type:json;not null"`
	CreatedAt         time.Time `gorm:"index:idx_pm_event_tenant_project_time,priority:3"`
}

func (deliveryEventRecord) TableName() string { return "pm_delivery_event" }

type capabilityRecord struct {
	ID              string `gorm:"primaryKey;size:32"`
	TenantID        string `gorm:"size:64;not null"`
	ResourceType    string `gorm:"size:16;not null"`
	ResourceID      string `gorm:"size:64;not null"`
	ResourceName    string `gorm:"size:128;not null"`
	CapabilityCodes []byte `gorm:"type:json;not null"`
	ValidFrom       *time.Time
	ValidUntil      *time.Time
	Status          string `gorm:"size:16;not null"`
	UsageScope      string `gorm:"size:16;not null"`
	// UserID 关联平台 user_id；IdentityStatus/IdentityCheckedAt 记录回基础平台复核的结果。
	UserID            string `gorm:"size:64;not null"`
	IdentityStatus    string `gorm:"size:16;not null"`
	IdentityCheckedAt *time.Time
	UpdatedAt         time.Time
	UpdatedBy         string `gorm:"size:64;not null"`
}

func (capabilityRecord) TableName() string { return "pm_capability" }

// siteRecord 是站点主数据的持久化形态。坐标用可空列存储：
// NULL 表示"尚未采集"，与坐标恰好为 0 是两回事。
type siteRecord struct {
	ID        string `gorm:"primaryKey;size:32"`
	TenantID  string `gorm:"size:64;not null"`
	SiteCode  string `gorm:"size:64;not null"`
	Name      string `gorm:"size:255;not null"`
	Address   string `gorm:"size:512;not null"`
	Latitude  *float64
	Longitude *float64
	Status    string `gorm:"size:16;not null"`
	Notes     string `gorm:"size:512;not null"`
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy string `gorm:"size:64;not null"`
}

func (siteRecord) TableName() string { return "pm_site" }
