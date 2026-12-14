package domain

import (
	"errors"
	"strings"
	"time"
)

type Project struct {
	SourceKind   string `json:"source_kind"`
	SourceID     string `json:"source_id,omitempty"`
	ScopeVersion uint64 `json:"scope_version"`
	// HistoricalMode 只在历史导入来源上有值（ARCHIVED/TERMINATED/TAKEOVER/DISPLAY_ONLY），
	// 用于列表筛选、详情展示与报销/统计口径排除。
	HistoricalMode    string `json:"historical_mode,omitempty"`
	TenantID          string `json:"-"`
	OwnerOrgID        string `json:"owner_org_id,omitempty"`
	ID                string `json:"id"`
	Name              string `json:"name"`
	Customer          string `json:"customer"`
	CustomerID        string `json:"customer_id,omitempty"`
	Contract          string `json:"contract"`
	ContractID        string `json:"contract_id"`
	ContractVersion   string `json:"contract_version,omitempty"`
	SupplementStatus  string `json:"supplement_status,omitempty"`
	Services          int    `json:"services"`
	Category          string `json:"category"`
	Team              string `json:"team"`
	Manager           string `json:"manager"`
	OwnerIdentityID   string `json:"owner_identity_id,omitempty"`
	ManagerIdentityID string `json:"manager_identity_id,omitempty"`
	Status            string `json:"status"`
	Progress          int    `json:"progress"`
	// ReportStage 是服务端派生的项目级报告阶段（与 Status 正交的维度）：
	// NONE/RECTIFYING/COMPILING/REVIEWED/ISSUED/ARCHIVED。
	// "" 表示尚未进入报告段（仍有服务项未到现场实施完成）或不可判定（未知报告状态、
	// 无服务项、全部终止）。前端只展示，不得自行拼装报告阶段集合。
	ReportStage string    `json:"report_stage,omitempty"`
	Due         string    `json:"due"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`

	// Risk 是服务端派生的风险标记：派生状态为异常处理中/已终止，或存在已终止服务项。
	// 由服务端统一计算，前端不得复刻该口径（此前前后端各写一遍，口径调整即不一致）。
	Risk bool `json:"risk"`
	// Version 是项目业务版本：读取方据此识别"我看到的是不是最新一版"，
	// 写入方可带上期望版本做条件更新（不匹配即 409 冲突）。
	Version uint64 `json:"version"`
}

type ServiceItem struct {
	TenantID           string              `json:"-"`
	ID                 string              `json:"id"`
	ProjectID          string              `json:"project_id"`
	SourceServiceID    string              `json:"source_service_id,omitempty"`
	Batch              string              `json:"batch"`
	Site               string              `json:"site"`
	SiteCode           string              `json:"site_code,omitempty"`
	Category           string              `json:"category"`
	Requirement        string              `json:"requirement"`
	System             string              `json:"system"`
	SystemLevel        string              `json:"system_level"`
	SystemStandard     string              `json:"system_standard"`
	Special            string              `json:"special"`
	TestMode           string              `json:"test_mode"`
	TeamLeadID         string              `json:"team_lead_id,omitempty"`
	ProjectManagerID   string              `json:"project_manager_id,omitempty"`
	EngineerIDs        []string            `json:"engineer_ids,omitempty"`
	EquipmentIDs       []string            `json:"equipment_ids,omitempty"`
	RequiredCodes      []string            `json:"required_codes,omitempty"`
	PlannedStart       string              `json:"planned_start,omitempty"`
	PlannedEnd         string              `json:"planned_end,omitempty"`
	ConflictStatus     string              `json:"conflict_status,omitempty"`
	TechReviewStatus   string              `json:"tech_review_status,omitempty"`
	TechReviewedAt     string              `json:"tech_reviewed_at,omitempty"`
	TechReviewedBy     string              `json:"tech_reviewed_by,omitempty"`
	TechReviewComment  string              `json:"tech_review_comment,omitempty"`
	ReportStatus       string              `json:"report_status,omitempty"`
	ReportUpdatedAt    string              `json:"report_updated_at,omitempty"`
	ReportUpdatedBy    string              `json:"report_updated_by,omitempty"`
	ReportRevision     uint64              `json:"report_revision"`
	ReportPreparedBy   string              `json:"report_prepared_by,omitempty"`
	ReportReviewedBy   string              `json:"report_reviewed_by,omitempty"`
	ReportIssuedBy     string              `json:"report_issued_by,omitempty"`
	Status             string              `json:"status"`
	ImplementationPlan *ImplementationPlan `json:"implementation_plan,omitempty"`
	// PenetrationWorkPackage 是内嵌交付工作包，随
	// 父项公开以提供跨角色一致投影，但绝不计为
	// 独立合同服务项。
	PenetrationWorkPackage *PenetrationWorkPackage `json:"penetration_work_package,omitempty"`

	// Version 是服务项状态版本：每次状态变更自增。读取方据此识别自己拿到的是不是最新一版，
	// 写入方可带上期望版本做条件更新（不匹配即 409 冲突），避免"后者静默覆盖前者"。
	Version uint64 `json:"version"`

	// PreparationConfirmed 仅在准备阶段有明确事件依据时区分待准备与待开始现场。
	PreparationConfirmed *bool `json:"preparation_confirmed,omitempty"`
}

// ReportRevision 是不可变报告版本台账投影。更正后仍保留该行；
// validity_status=VOID 阻止新下载，同时完整保留旧审计和下载历史。
type ReportRevision struct {
	ReviewRequired      bool   `json:"review_required"`
	ID                  uint64 `json:"id"`
	ServiceItemID       string `json:"service_item_id"`
	SubjectType         string `json:"subject_type"`
	SubjectID           string `json:"subject_id"`
	Revision            uint64 `json:"revision"`
	Status              string `json:"status"`
	ValidityStatus      string `json:"validity_status"`
	CorrectionRequestID string `json:"correction_request_id,omitempty"`
	CorrectionReason    string `json:"correction_reason,omitempty"`
	FileID              string `json:"file_id,omitempty"`
	FileName            string `json:"file_name,omitempty"`
	FileMIME            string `json:"file_mime,omitempty"`
	FileSize            uint64 `json:"file_size,omitempty"`
	FileSHA256          string `json:"file_sha256,omitempty"`
	PreparedBy          string `json:"prepared_by,omitempty"`
	PreparedAt          string `json:"prepared_at,omitempty"`
	ReviewedBy          string `json:"reviewed_by,omitempty"`
	ReviewedAt          string `json:"reviewed_at,omitempty"`
	IssuedBy            string `json:"issued_by,omitempty"`
	IssuedAt            string `json:"issued_at,omitempty"`
	ArchivedBy          string `json:"archived_by,omitempty"`
	ArchivedAt          string `json:"archived_at,omitempty"`
	InvalidatedBy       string `json:"invalidated_by,omitempty"`
	InvalidatedAt       string `json:"invalidated_at,omitempty"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
}

type Rule struct {
	TenantID  string `json:"-"`
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	Trigger   string `json:"trigger"`
	Enabled   bool   `json:"enabled"`
	Updated   string `json:"updated"`
	Notes     string `json:"notes,omitempty"`
	UpdatedBy string `json:"-"`
	// CheckType / Threshold 用于预警规则。
	CheckType string `json:"check_type,omitempty"`
	Threshold string `json:"threshold,omitempty"`
	// Target 是自动化站内通知的项目角色码，必须来自服务端角色目录。
	Target string `json:"target,omitempty"`
	// RoleCode / FieldName / AccessLevel 用于字段级权限。
	RoleCode    string `json:"role_code,omitempty"`
	FieldName   string `json:"field_name,omitempty"`
	AccessLevel string `json:"access_level,omitempty"`
	// Status / DeadlineHours / RemindHours 用于 SLA 规则。
	Status        string `json:"status,omitempty"`
	DeadlineHours int    `json:"deadline_hours,omitempty"`
	RemindHours   int    `json:"remind_hours,omitempty"`
}

type Snapshot struct {
	Projects     []Project     `json:"projects"`
	ServiceItems []ServiceItem `json:"service_items"`
	Rules        []Rule        `json:"rules"`
}

type Dashboard struct {
	TenantID         string `json:"tenant_id,omitempty"`
	ProjectCount     int    `json:"project_count"`
	InFlightProjects int    `json:"in_flight_projects"`
	RiskProjects     int    `json:"risk_projects"`
	// PendingProjectCreation 为租户全范围，仅向项目创建者和
	// 技术总监展示。Available=false 表示无法查询合同依赖；
	// 零仍是可区分的真实业务结果。
	PendingProjectCreation          int  `json:"pending_project_creation"`
	PendingProjectCreationAvailable bool `json:"pending_project_creation_available"`
	// UnknownStatusItems 是无法识别的服务项状态数量（数据异常）。
	// 这类状态会被保守地按最滞后处理，因此必须显式暴露，避免项目状态静默变化而无人发现。
	UnknownStatusItems int            `json:"unknown_status_items"`
	ServiceItems       int            `json:"service_items"`
	StatusCounts       map[string]int `json:"status_counts"`
	// ReportStageCounts 是按项目级派生报告阶段分组的项目数（与监控快照
	// report_stage_counts 同一口径）。空阶段（未进入报告段/不可判定）不进桶，
	// 各桶之和可能小于 ProjectCount。服务端初始化为空 map，始终非 nil。
	ReportStageCounts map[string]int `json:"report_stage_counts"`
}

// SlaOverdueItem 是超期/临近超期服务项的投影。Kind 区分两类口径：
// PLAN_END_OVERDUE 按计划完成时间判定；STATUS_DEADLINE_* 按 pm_sla 规则对
// 「停留在某状态的时长」判定（UpdatedAt 即进入当前状态的时间，每次状态推进都会刷新）。
type SlaOverdueItem struct {
	ID            string `json:"id"`
	ProjectID     string `json:"project_id"`
	ProjectName   string `json:"project_name,omitempty"`
	Site          string `json:"site"`
	Category      string `json:"category"`
	Status        string `json:"status"`
	PlannedEnd    string `json:"planned_end,omitempty"`
	OverdueHours  int64  `json:"overdue_hours"`
	Kind          string `json:"kind"`
	RuleName      string `json:"rule_name,omitempty"`
	RuleStatus    string `json:"rule_status,omitempty"`
	DeadlineHours int    `json:"deadline_hours,omitempty"`
	// UpdatedAt 供应用层按 SLA 规则计算停留时长，不对外输出。
	UpdatedAt time.Time `json:"-"`
	// StatusChangedAt 是服务项进入当前状态的时刻，是 SLA 停留时长的唯一基准。
	StatusChangedAt time.Time `json:"-"`
	// ReportStage 是命中的报告阶段 SLA 维度（RECTIFYING..ARCHIVED），
	// 仅报告阶段规则填充；状态规则与计划完成口径留空。
	ReportStage string `json:"report_stage,omitempty"`
	// ReportStatus 是服务项当前的报告阶段码，仅用于匹配报告阶段 SLA 规则，
	// 不对外输出（对外只暴露命中的 ReportStage）。
	ReportStatus string `json:"-"`
	// ReportChangedAt 是服务项进入当前报告阶段的时刻（pm_service_item.report_updated_at），
	// 报告阶段 SLA 用它计时——不能用 status_changed_at：现场完成时间远早于报告推进。
	ReportChangedAt time.Time `json:"-"`
	// RuleDimension 区分本次命中的规则维度（STATUS/REPORT），
	// 通知幂等键必须带上它：同一服务项同一天可能同时命中状态规则与报告阶段规则。
	RuleDimension string `json:"rule_dimension,omitempty"`
}

// SLA 口径常量。
const (
	SlaKindPlanEndOverdue    = "PLAN_END_OVERDUE"
	SlaKindStatusOverdue     = "STATUS_DEADLINE_OVERDUE"
	SlaKindStatusApproaching = "STATUS_DEADLINE_APPROACHING"
)

// SLA 规则维度：同一服务项在同一天可能同时命中「状态停留」与「报告阶段停留」两条规则，
// 二者的 Kind 相同，必须靠维度区分通知幂等键。
const (
	SlaDimensionStatus = "STATUS"
	SlaDimensionReport = "REPORT"
)

// Site 是站点主数据：项目/服务项的 site 原本是从合同复制的自由文本，
// 既无法按站点聚合，也没有坐标可供比对。站点台账给它一个稳定编码与坐标。
type Site struct {
	ID        string  `json:"id"`
	TenantID  string  `json:"-"`
	SiteCode  string  `json:"site_code"`
	Name      string  `json:"name"`
	Address   string  `json:"address,omitempty"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	// HasCoordinates 区分"坐标为 0"与"尚未采集"：0,0 是合法坐标（几内亚湾），
	// 因此不能拿零值当缺失判断。
	HasCoordinates bool   `json:"has_coordinates"`
	Status         string `json:"status"`
	Notes          string `json:"notes,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// ValidateSite 校验站点档案：编码与名称必填，坐标必须在合法经纬度范围内。
// 坐标可选（尚未采集），但一旦给出就必须合法——错误的坐标比没有坐标更危险。
func ValidateSite(item Site) error {
	if strings.TrimSpace(item.SiteCode) == "" || strings.TrimSpace(item.Name) == "" {
		return errors.New("site code and name are required")
	}
	if item.Status != "" && item.Status != "ACTIVE" && item.Status != "DISABLED" {
		return errors.New("site status must be ACTIVE or DISABLED")
	}
	if item.HasCoordinates || item.Latitude != 0 || item.Longitude != 0 {
		if item.Latitude < -90 || item.Latitude > 90 {
			return errors.New("site latitude must be between -90 and 90")
		}
		if item.Longitude < -180 || item.Longitude > 180 {
			return errors.New("site longitude must be between -180 and 180")
		}
	}
	return nil
}
