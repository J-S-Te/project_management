package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/j-s-te/project-management/internal/application"
	"github.com/j-s-te/project-management/internal/auditctx"
	"github.com/j-s-te/project-management/internal/config"
	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/handover"
	"github.com/j-s-te/project-management/internal/platform"
	"github.com/oklog/ulid/v2"
)

type Identity interface {
	Authenticate(context.Context, *http.Request) (platform.Principal, error)
}
type OIDCFlow interface {
	Login(http.ResponseWriter, *http.Request)
	Callback(http.ResponseWriter, *http.Request)
	Logout(http.ResponseWriter, *http.Request)
	LogoutLocal(http.ResponseWriter, *http.Request)
	BackchannelLogout(http.ResponseWriter, *http.Request)
}

// SessionActivityReporter 由支持"空闲 + 绝对"双期限的身份实现：GET /auth/me 读取
// 剩余时间，POST /auth/activity 消费显式用户交互续期。未实现该接口的身份（测试桩、
// 纯机器装配）保持既有行为：/auth/me 不追加字段，/auth/activity 返回身份未配置。
type SessionActivityReporter interface {
	SessionIdleStatus(context.Context, *http.Request) (platform.SessionIdleStatus, error)
	TouchSessionActivity(context.Context, *http.Request) (platform.SessionIdleStatus, error)
}

type Handler struct {
	handover         *handover.Service
	service          *application.Service
	identity         Identity
	sessionActivity  SessionActivityReporter
	audit            platform.AuditReporter
	logger           *slog.Logger
	workflowShutdown <-chan struct{}
	workflowLicense  CommercialLicenseGate
}

// IntegrationDestinationStatus 是启动期审计/通知目的地的只读状态（BIZ-XAPI-10）。
// 只包含开关与是否配置，不包含任何凭据值；/readyz 用它区分 503 与 degraded。
type IntegrationDestinationStatus struct {
	AuditRequired          bool
	AuditConfigured        bool
	NotificationRequired   bool
	NotificationConfigured bool
}

// RouterOptions 统一收口可选的服务间集成配置，未启用集成的调用方无需传入占位参数。
type RouterOptions struct {
	// WorkflowShutdown 结束 SSE 读取，便于 HTTP 服务排空普通业务请求。
	WorkflowShutdown    <-chan struct{}
	Reimbursement       *ReimbursementOptions
	SettlementReference *SettlementReferenceOptions
	CRMProjectHistory   platform.ClientCredentialsTokenVerifier
	CommercialLicense   CommercialLicenseGate
	ContractImport      *ContractImportOptions
	ContractIntegration *ContractIntegrationOptions
	HandoverIntegration *HandoverIntegrationOptions
	// HandoverService 是人员交接协议的领域服务；与 HandoverIntegration 一并注入。
	HandoverService       *handover.Service
	DashboardIntegration  *DashboardIntegrationOptions
	ProjectSnapshotLimits application.ProjectSnapshotLimits
	// IntegrationDestinations 是审计/通知目的地配置状态；未注入时沿用进程环境判定。
	IntegrationDestinations *IntegrationDestinationStatus
	// PendingMigrations 是启动时检测到的未应用迁移。非空表示库结构落后于代码：
	// 就绪检查直接判为 not_ready，避免带着缺失的列/表对外提供写服务（写路径只会报 500）。
	PendingMigrations []string
	// Capabilities 是 C14 的能力维度快照（原生项目、合同联动、审批校验等），
	// 由装配层按配置注入；可选未启用只反映在 state=disabled，不影响整体就绪。
	Capabilities map[string]any
}

// NewRouter 构造业务和受控机器接口的HTTP路由。
// 参数：service 为业务服务，identity 为用户身份，audit 为审计，logger 为日志，options 为机器/许可选项。
// 返回值：装配完成的Gin路由。
func NewRouter(service *application.Service, identity Identity, audit platform.AuditReporter, logger *slog.Logger, options ...RouterOptions) *gin.Engine {
	h := &Handler{service: service, identity: identity, audit: audit, logger: logger}
	// 只有实现了 SessionActivityReporter 的身份才启用空闲续期行为；未实现时保持
	// 既有装配兼容（/auth/me 不追加字段、/auth/activity 返回身份未配置）。
	if reporter, ok := identity.(SessionActivityReporter); ok {
		h.sessionActivity = reporter
	}
	if len(options) > 0 {
		h.handover = options[0].HandoverService
		h.workflowShutdown = options[0].WorkflowShutdown
		h.workflowLicense = options[0].CommercialLicense
	}
	router := gin.New()
	router.Use(gin.Recovery(), requestID(), securityHeaders())
	auditStatus := "disabled"
	if audit != nil {
		auditStatus = "enabled"
	}
	// 就绪与存活分离：/healthz 只表进程活着（并带出待迁移数量，便于巡检发现），
	// /readyz 在"库结构落后于代码"或审计未就绪时返回 503，让部署流水线在放量前拦住。
	var routerOptions RouterOptions
	if len(options) > 0 {
		routerOptions = options[0]
	}
	snapshotLimits := routerOptions.ProjectSnapshotLimits
	if snapshotLimits == (application.ProjectSnapshotLimits{}) {
		snapshotLimits = application.DefaultProjectSnapshotLimits()
	}
	if err := snapshotLimits.Validate(); err != nil {
		panic(err)
	}
	pendingMigrations := routerOptions.PendingMigrations
	// 未显式注入时沿用进程环境判定，保持既有调用方行为不变。
	integrationDestinations := routerOptions.IntegrationDestinations
	explicitIntegrationStatus := integrationDestinations != nil
	if integrationDestinations == nil {
		integrationDestinations = &IntegrationDestinationStatus{AuditRequired: auditRequired(), AuditConfigured: audit != nil}
	}
	router.Use(commercialLicenseMiddleware(routerOptions.CommercialLicense))
	router.GET("/healthz", func(c *gin.Context) {
		writeData(c, http.StatusOK, map[string]any{"status": "ok", "audit": auditStatus, "pending_migrations": len(pendingMigrations)})
	})
	router.GET("/readyz", func(c *gin.Context) {
		status := http.StatusOK
		state := "ready"
		degraded := make([]string, 0, 2)
		body := map[string]any{"status": state, "audit": auditStatus, "pending_migrations": pendingMigrations}
		// B4：审计 Outbox 投递器的启动状态必须可观测。投递循环只在审计发布器
		// 配置完整时启动（见 cmd/api/main.go），配置缺失时事务审计仍写入
		// prj_audit_outbox 却永不投递。这里只表达启动事实，不在探针里做重查询。
		auditOutboxDispatcher := "disabled"
		if integrationDestinations.AuditConfigured {
			auditOutboxDispatcher = "running"
		}
		body["audit_outbox_dispatcher"] = auditOutboxDispatcher
		body["audit_outbox_required"] = integrationDestinations.AuditRequired
		if explicitIntegrationStatus {
			body["integrations"] = map[string]any{
				"audit":        map[string]any{"required": integrationDestinations.AuditRequired, "configured": integrationDestinations.AuditConfigured},
				"notification": map[string]any{"required": integrationDestinations.NotificationRequired, "configured": integrationDestinations.NotificationConfigured},
			}
		}
		// C14：能力维度快照（装配层按配置注入）；可选未启用不进入 degraded。
		if routerOptions.Capabilities != nil {
			body["capabilities"] = routerOptions.Capabilities
		}
		if len(pendingMigrations) > 0 {
			status = http.StatusServiceUnavailable
			body["status"] = "migrations_pending"
			body["hint"] = "库结构落后于代码，请先执行 project-migrate（后端镜像内的 /usr/local/bin/project-migrate）再放量"
		} else if integrationDestinations.AuditRequired && !integrationDestinations.AuditConfigured {
			// BIZ-XAPI-10：审计必开但目的地缺失 → 失败关闭（503）。
			status = http.StatusServiceUnavailable
			body["status"] = "not_ready"
			degraded = append(degraded, "PLATFORM_AUDIT")
		}
		if integrationDestinations.NotificationRequired && !integrationDestinations.NotificationConfigured {
			// 通知缺失不阻断启动：/readyz 200 degraded，让部署与巡检看见积压风险。
			if status == http.StatusOK {
				body["status"] = "degraded"
			}
			degraded = append(degraded, "PLATFORM_NOTIFICATION")
		}
		// 审计可选但发布器未配置时（!required && disabled）不改变整体就绪结论：
		// 该降级由上面新增的 audit_outbox_dispatcher=disabled + audit_outbox_required=false
		// 两个字段表达，不新造状态值、也不新增 503。
		if len(degraded) > 0 && explicitIntegrationStatus {
			body["degraded_destinations"] = degraded
		}
		writeData(c, status, body)
	})
	if integration := routerOptions.Reimbursement; integration != nil && integration.Enabled {
		read := router.Group("/internal/v1/reimbursement", h.authenticateReimbursement(integration.ReferenceVerifier))
		read.POST("/project-references/search", h.expenseSearch)
		read.POST("/project-references/batch-validate", h.expenseBatchValidate)
		write := router.Group("/internal/v1/reimbursement", h.authenticateReimbursement(integration.SpendVerifier))
		write.POST("/spend-snapshots", h.expenseSpendSnapshot)
		write.GET("/spend-snapshots/reconciliation", h.expenseReconcile)
		write.POST("/spend-snapshots/rebuild", h.expenseRebuild)
	}
	if integration := routerOptions.SettlementReference; integration != nil && integration.Enabled {
		internal := router.Group("/internal/v1/settlement")
		internal.Use(h.authenticateSettlementReference(*integration))
		internal.GET("/project-references/:projectID", h.settlementProjectReference)
	}
	if verifier := routerOptions.CRMProjectHistory; verifier != nil {
		router.GET(crmProjectHistoryPath, authenticateCRMProjectHistory(verifier), h.crmProjectHistory)
	}
	importOptions := ContractImportOptions{}
	if routerOptions.ContractImport != nil {
		importOptions = *routerOptions.ContractImport
	}
	imports := router.Group("/internal/v1/contract-imports")
	imports.Use(h.authenticateContractImport(importOptions), h.auditWrites())
	imports.GET("/capabilities", func(c *gin.Context) { h.contractImportCapabilities(c, importOptions.Enabled) })
	imports.POST("/project-bindings", func(c *gin.Context) { h.bindContractImport(c, importOptions.Enabled) })
	imports.GET("/project-bindings/:origin_import_item_id", h.getContractImportBinding)
	if integration := routerOptions.ContractIntegration; integration != nil && integration.Enabled {
		internal := router.Group("/internal/v1")
		internal.Use(h.authenticateContractIntegration(*integration), h.auditWrites())
		internal.POST("/contracts/activate", h.activateContract)
		internal.GET("/contracts/detection-categories", h.listContractDetectionCategories)
	}
	if integration := routerOptions.HandoverIntegration; integration != nil && integration.Enabled {
		internal := router.Group("/internal/v1")
		internal.Use(h.authenticateHandoverIntegration(*integration), h.auditWrites())
		internal.POST("/handover/freeze", h.handoverFreeze)
		internal.GET("/handover/responsibilities", h.handoverResponsibilities)
		internal.POST("/handover/transfers", h.handoverTransfer)
		internal.GET("/handover/transfers/:item_id", h.handoverReceipt)
		internal.POST("/handover/complete", h.handoverComplete)
	}
	if integration := routerOptions.DashboardIntegration; integration != nil && integration.Enabled {
		daInternal := router.Group("/internal/v1")
		daInternal.Use(h.authenticateDashboardIntegration(*integration), h.auditWrites())
		daInternal.GET("/dashboard", h.dashboard)
		daInternal.GET("/dashboard/reports", h.reportDashboard)
		daInternal.GET("/dashboard/metrics", h.metricFacts)
		daInternal.GET("/dashboard/metrics/stream", h.metricFactsStream)
		daInternal.GET("/dashboard/projects/snapshot", h.projectSnapshot(snapshotLimits))
	}
	if flow, ok := identity.(OIDCFlow); ok {
		router.GET("/auth/login", func(c *gin.Context) { flow.Login(c.Writer, c.Request) })
		router.GET("/auth/callback", func(c *gin.Context) { flow.Callback(c.Writer, c.Request) })
		router.GET("/auth/logout", func(c *gin.Context) { flow.Logout(c.Writer, c.Request) })
		router.POST("/auth/local-logout", func(c *gin.Context) { flow.LogoutLocal(c.Writer, c.Request) })
		router.POST("/auth/backchannel-logout", func(c *gin.Context) { flow.BackchannelLogout(c.Writer, c.Request) })
		router.GET("/logged-out", loggedOut)
	}
	api := router.Group("/api/v1")
	if lifecycle, ok := identity.(interface {
		SessionState(http.ResponseWriter, *http.Request)
		Activity(http.ResponseWriter, *http.Request)
	}); ok {
		router.GET("/auth/session", func(c *gin.Context) { lifecycle.SessionState(c.Writer, c.Request) })
		router.POST("/auth/activity", func(c *gin.Context) { lifecycle.Activity(c.Writer, c.Request) })
	}
	// SEC-D11：cookie 会话写请求必须通过同源 Origin 校验（失败关闭）；
	// 放在 auditWrites 之后，使跨站拒绝尝试同样进入审计。
	api.Use(h.securityFailures(), h.authenticate(), h.auditWrites(), h.requireSameOriginWrite())
	api.GET("/auth/me", h.me)
	// 显式用户交互续期：只有该接口推进 last_interactive_at；普通业务请求只更新
	// last_seen_at。空闲到期由前端探测 401 后回本系统登录，不写全账号登出。
	api.POST("/auth/activity", h.activity)
	api.GET("/navigation", require("project.read"), h.navigation)
	api.GET("/role-catalog", require("project.read"), h.roleCatalog)
	api.GET("/rule-configuration-catalog", require("project.read"), h.ruleConfigurationCatalog)
	api.GET("/audit-outbox/failed", require("project_rule.manage"), h.listFailedAuditEvents)
	api.POST("/audit-outbox/failed/:id/retry", require("project_rule.manage"), h.retryFailedAuditEvent)
	api.GET("/dashboard", require("project.read"), h.dashboard)
	api.GET("/projects", require("project.read"), h.listProjects)
	api.GET("/projects-monitoring", require("project.read"), h.monitorProjects)
	api.GET("/approved-contracts", require("project.create"), h.listApprovedContracts)
	// BIZ-XAPI-09：已审批合同选择器按关键字 + 游标搜索。不能复用
	// /approved-contracts/search：与 /approved-contracts/:contractID 同段静态/参数
	// 混用会触发 gin 路由冲突。
	api.GET("/approved-contract-options", require("project.create"), h.searchApprovedContractOptions)
	api.GET("/projects/:id/supplement-contracts", require("project.decomposition.manage"), h.listSupplementContracts)
	api.GET("/approved-contracts/:contractID/service-items", require("project.create"), h.listApprovedContractServiceItems)
	api.GET("/project-creation-capabilities", requireAny("project.read", "project.create"), h.projectCreationCapabilities)
	// 历史项目导入：与 /projects/:id 同段静态/参数混用会触发 gin 路由冲突，故用独立前缀。
	api.GET("/history-import/template", require("project.history.import"), h.historicalImportTemplate)
	api.GET("/history-import/setting", require("project.history.import"), h.getHistoricalImportSetting)
	api.PUT("/history-import/setting", require("project.history.import"), h.putHistoricalImportSetting)
	api.POST("/history-import/preview", require("project.history.import"), h.previewHistoricalImport)
	api.POST("/history-import/commit", require("project.history.import"), h.importHistoricalProjects)
	api.GET("/history-import/batches", require("project.history.import"), h.listHistoricalImportBatches)
	api.GET("/history-import/batches/:id", require("project.history.import"), h.getHistoricalImportBatch)
	api.POST("/history-import/batches/:id/revert", require("project.history.import"), h.revertHistoricalImportBatch)
	api.POST("/history-import/projects/:sourceID/revision", require("project.history.import"), h.reviseHistoricalProject)
	api.GET("/history-import/projects/:sourceID/record", require("project.history.import"), h.getHistoricalImportRecord)
	api.POST("/history-import/report-files", require("project.history.import"), h.uploadHistoricalReportFile)
	api.POST("/native-projects", require("project.create"), h.createNativeProject)
	api.GET("/projects/:id/expense-participants", require("project.expense_participant.manage"), h.expenseParticipants)
	api.PUT("/projects/:id/expense-participants", require("project.expense_participant.manage"), h.expenseManageParticipant)
	api.GET("/projects/:id/reimbursement-spend", require("project.reimbursement_spend.read"), h.expenseSpendSummary)
	api.GET("/projects/:id/native-scope", require("project.read"), h.nativeScope)
	api.POST("/projects/:id/native-scope-changes", require("project.decomposition.manage"), h.requestNativeScope)
	api.POST("/projects/:id/native-scope-changes/:changeID/decision", require("project.native_scope.approve"), h.decideNativeScope)
	api.POST("/projects/:id/native-scope-changes/:changeID/withdraw", require("project.decomposition.manage"), h.withdrawNativeScope)
	api.POST("/projects", require("project.create"), h.createProject)
	// 用户会话建项：合同号、客户与服务项必须由应用层按 contract_id 权威回读，
	// 浏览器提交的同名字段不作为依据（见 activateContractFromUser）。
	api.POST("/contracts/activate", require("project.contract.import"), h.activateContractFromUser)
	api.GET("/projects/:id", require("project.read"), h.getProject)
	api.POST("/projects/:id/decomposition-adjustments", require("project.decomposition.manage"), h.adjustDecomposition)
	// 补充协议分支的受控退出（BIZ-PROJECT-04）：确认拆解不再静默清零 supplement_status，
	// 拆解已推进、无法重建清单时必须走这次显式关账。
	api.POST("/projects/:id/supplement-closure", require("project.decomposition.manage"), h.closeSupplement)
	api.GET("/workflow/stream", require("project.read"), h.workflowStream)
	api.GET("/delivery-events", require("project.read"), h.listDeliveryEvents)
	api.GET("/delivery/sla-overdue", require("project.read"), h.listSlaOverdue)
	// 现场完成按服务项推进：多服务项项目里先做完的项不必等最后一个动作"顺带"完成。
	api.POST("/service-items/:id/field-complete", require("project.field.complete"), h.completeServiceItemField)
	// 缺项判定下推服务端（BIZ-PROJECT-06）：按服务项完整事件流给出缺项与已具备的证据明细，
	// 前端不再用"租户最近 500 条事件"的窗口近似推导缺项。
	api.GET("/service-items/:id/field-evidence", require("project.read"), h.getServiceItemFieldEvidence)
	api.GET("/service-items", require("project.read"), h.listServiceItems)
	api.GET("/service-items/:id/penetration-work-package", require("project.read"), h.getPenetrationWorkPackage)
	api.GET(penetrationEngineerUsernameRoute, require("project.implementation.plan"), h.findPenetrationEngineerByUsername)
	api.POST("/service-items/:id/penetration-work-package", require("project.implementation.plan"), h.ensurePenetrationWorkPackage)
	api.PUT("/service-items/:id/penetration-work-package/decision", require("project.implementation.plan"), h.savePenetrationDecision)
	api.PUT("/service-items/:id/penetration-work-package/plan", require("project.implementation.plan"), h.savePenetrationPlan)
	api.POST("/service-items/:id/penetration-work-package/execution", requireAny("project.field.execute", "project.implementation.plan"), h.advancePenetrationExecution)
	api.GET("/service-items/:id/penetration-work-package/report-revisions", require("project.read"), h.listPenetrationReportRevisions)
	api.PUT("/service-items/:id/penetration-work-package/report-artifact", require("project.report.prepare"), h.registerPenetrationReportArtifact)
	api.POST("/service-items/:id/penetration-work-package/report-status", requireAny("project.report.prepare", "project.report.review", "project.report.issue", "project.report.archive"), h.advancePenetrationReport)
	api.GET("/service-items/:id/report-revisions", require("project.read"), h.listReportRevisions)
	api.GET("/service-items/:id/report-reviews", require("project.read"), h.metricReviewList)
	api.GET("/service-items/:id/report-reviews/current", require("project.read"), h.metricReviewCurrent)
	api.POST("/service-items/:id/report-reviews/submit", require("project.report.prepare"), h.metricReviewCommand(false))
	api.POST("/service-items/:id/report-reviews/decision", require("project.report.review"), h.metricReviewCommand(true))
	api.GET("/metric-facts/capacities", require("project.read"), h.metricResourceList("capacities"))
	api.GET("/service-items/:id/metric-facts/capacities", require("project.read"), h.metricItemResourceList("capacities"))
	api.GET("/service-items/:id/metric-facts/usages", require("project.read"), h.metricItemResourceList("usages"))
	api.POST("/metric-facts/capacities", requireAny("project.person_capacity.manage", "project.equipment_capacity.manage"), h.metricCapacityPublish)
	api.GET("/metric-facts/usages", require("project.read"), h.metricResourceList("usages"))
	api.POST("/metric-facts/usages", require("project.resource_usage.record"), h.metricUsageCreate)
	api.POST("/metric-facts/usages/:usageID/submit", require("project.resource_usage.record"), h.metricUsageCommand("SUBMIT"))
	api.POST("/metric-facts/usages/:usageID/cancel", require("project.resource_usage.record"), h.metricUsageCommand("CANCEL"))
	api.POST("/metric-facts/usages/:usageID/decision", require("project.resource_usage.confirm"), h.metricUsageCommand("DECISION"))
	api.POST("/metric-facts/usages/batch-decision", requireAny("project.resource_usage.record", "project.resource_usage.confirm"), h.metricUsageBatch)
	api.GET("/metric-facts/calendar", require("project.read"), h.metricCalendarList)
	api.PUT("/metric-facts/calendar", requireAny("project.person_capacity.manage", "project.equipment_capacity.manage"), h.metricCalendarSave)
	api.GET("/metric-facts/calendar-exceptions", require("project.read"), h.metricCalendarExceptionList)
	api.POST("/metric-facts/calendar-exceptions", requireAny("project.person_capacity.manage", "project.equipment_capacity.manage"), h.metricCalendarExceptionSave)
	api.DELETE("/metric-facts/calendar-exceptions/:id", requireAny("project.person_capacity.manage", "project.equipment_capacity.manage"), h.metricCalendarExceptionDelete)
	api.POST("/metric-facts/capacities/generate", requireAny("project.person_capacity.manage", "project.equipment_capacity.manage"), h.metricCapacityGenerate)
	api.GET("/service-items/:id/metric-usage-candidates", require("project.read"), h.metricUsageCandidates)
	api.POST("/service-items/:id/metric-usage-candidates/apply", require("project.resource_usage.record"), h.metricUsageCandidateApply)
	api.GET("/metric-facts/auto-confirm", require("project.resource_usage.confirm"), h.metricAutoConfirmGet)
	api.PUT("/metric-facts/auto-confirm", require("project.resource_usage.confirm"), h.metricAutoConfirmPut)

	api.POST("/service-items/:id/evidence", requireAny("project.field.execute", "project.deviation.report", "project.report.prepare"), h.uploadEvidence)
	api.PUT("/service-items/:id/report-revisions/:revision/artifact", require("project.report.prepare"), h.registerReportArtifact)
	// 目录与字典类只读接口统一以 project.read 为基线：这些接口只提供表单下拉选项
	// （团队负责人 / 项目经理 / 工程师 / 设备 / 能力码），参与项目工作的角色都需要渲染
	// 这些表单，而分配、指派、维护等写操作仍由各自的 assign/manage 权限单独把守。
	api.GET("/personnel", requireAny("project.read", "project.team.assign", "project.execution.assign", "project.resource.manage"), h.listPersonnel)
	api.GET("/qualified-personnel", requireAny("project.read", "project.team.assign", "project.execution.assign"), h.listQualifiedPersonnel)
	// 批量把已保存的 user_id 翻译成姓名：团队负责人 / 项目经理 / 工程师在界面上不得显示 ULID。
	api.GET("/personnel/names", requireAny("project.read", "project.team.assign", "project.execution.assign"), h.resolvePersonnelNames)
	api.POST("/service-items/confirm", require("service_item.confirm"), h.confirmServiceItems)
	api.POST("/service-items/:id/team-assignment", require("project.team.assign"), h.assignTeam)
	api.POST("/service-items/:id/team-assignment/revoke", require("project.team.revoke"), h.revokeTeamAssignment)
	api.POST("/service-items/:id/decomposition-return", require("project.decomposition.manage"), h.returnToDecomposition)
	api.POST("/service-items/:id/execution-assignment", require("project.execution.assign"), h.assignExecutionTeam)
	api.POST("/service-items/:id/execution-assignment/revoke", require("project.execution.revoke"), h.revokeExecutionAssignment)
	api.POST("/service-items/:id/implementation-plan", require("project.implementation.plan"), h.planImplementation)
	api.POST("/service-items/:id/implementation-plan/revoke", require("project.implementation.revoke"), h.revokeImplementationPlan)
	api.POST("/service-items/:id/preparation", require("project.implementation.plan"), h.startPreparation)
	api.POST("/service-items/:id/preparation/revoke", require("project.implementation.revoke"), h.revokePreparation)
	api.POST("/service-items/:id/field-start", require("project.field.execute"), h.startFieldExecution)
	api.POST("/service-items/:id/field-return", require("project.rollback.request"), h.returnFieldToPreparation)
	api.POST("/service-items/:id/field-check-ins", require("project.field.execute"), h.checkInField)
	api.POST("/service-items/:id/field-signatures", require("project.field.execute"), h.captureFieldSignature)
	api.GET("/approval-tasks", require("project.read"), h.approvalTasks)
	api.POST("/service-items/:id/rollback-requests", require("project.rollback.request"), h.requestRollback)
	api.POST("/service-items/:id/rollback-requests/:request_id/withdraw", require("project.rollback.request"), h.withdrawRollback)
	api.POST("/service-items/:id/rollback-requests/:request_id/decision", require("project.rollback.approve"), h.decideRollback)
	api.POST("/service-items/:id/report-corrections", require("project.report.correction.request"), h.requestReportCorrection)
	api.POST("/service-items/:id/report-corrections/:request_id/decision", require("project.report.correction.approve"), h.decideReportCorrection)
	api.POST("/service-items/:id/field-records", require("project.field.execute"), h.submitFieldRecord)
	api.POST("/service-items/:id/deviations", require("project.deviation.report"), h.reportDeviation)
	api.POST("/deviations/:id/review", require("project.deviation.review"), h.reviewDeviation)
	api.GET("/capabilities", requireAny("project.read", "project.resource.read"), h.listCapabilities)
	api.PUT("/capabilities", require("project.resource.manage"), h.upsertCapability)
	api.POST("/capabilities/import", require("project.resource.manage"), h.importCapabilities)
	api.GET("/capabilities/import/template", require("project.resource.manage"), h.capabilityImportTemplate)
	api.POST("/capabilities/import/preview", require("project.resource.manage"), h.previewCapabilitiesImport)
	// 回基础平台复核人员资质档案：资质在本系统维护，人员是否真实存在由平台回答。
	api.POST("/capabilities/sync-identities", require("project.resource.manage"), h.syncPersonnelIdentities)
	api.GET("/capabilities/export", require("project.resource.read"), h.exportCapabilities)
	api.GET("/equipment", requireAny("project.read", "project.device.read"), h.listEquipment)
	api.GET("/service-items/:id/equipment-reservations", requireAny("project.implementation.plan", "project.read"), h.listEquipmentReservations)
	api.POST("/service-items/:id/equipment-return", requireAny("project.implementation.plan", "project.device.manage"), h.returnEquipment)
	api.PUT("/equipment", require("project.device.manage"), h.upsertEquipment)
	api.POST("/equipment/import", require("project.device.manage"), h.importEquipment)
	api.GET("/equipment/import/template", require("project.device.manage"), h.equipmentImportTemplate)
	api.POST("/equipment/import/preview", require("project.device.manage"), h.previewEquipmentImport)
	api.DELETE("/equipment/:resource_id", require("project.device.manage"), h.deleteEquipment)
	// 站点台账：站点是项目/服务项的公共主数据，读以 project.read 为基线，
	// 写沿用资源主数据权限 project.resource.manage。
	api.GET("/sites", require("project.read"), h.listSites)
	api.PUT("/sites", require("project.resource.manage"), h.upsertSite)
	api.DELETE("/sites/:site_code", require("project.resource.manage"), h.deleteSite)
	api.GET("/rules", require("project.read"), h.listRules)
	api.POST("/rules", requireAny("project_rule.manage", "project.field_permission.manage", "project.capability_code.manage"), h.createRule)
	api.PATCH("/rules/:id", requireAny("project_rule.manage", "project.field_permission.manage", "project.capability_code.manage"), h.updateRule)
	api.PUT("/rules/:id", requireAny("project_rule.manage", "project.field_permission.manage", "project.capability_code.manage"), h.updateConfigRule)
	// 删除与新建、编辑同权：路由层按三类规则权限并集粗放行，
	// 具体 kind 的最小权限判定在应用层执行。
	api.DELETE("/rules/:id", requireAny("project_rule.manage", "project.field_permission.manage", "project.capability_code.manage"), h.deleteRule)
	// 合同拆解规则配置 v2（原型 PG-CFG-01）：默认分组规则 / 检测类别域 / 覆盖规则。
	// 读以 project.read 为基线（页面要展示当前配置），写统一由 project_rule.manage 把关。
	api.GET("/split-policy", require("project.read"), h.getSplitPolicy)
	api.PUT("/split-policy", require("project_rule.manage"), h.saveSplitPolicy)
	api.GET("/detection-categories", require("project.read"), h.listDetectionCategories)
	api.POST("/detection-categories", require("project_rule.manage"), h.saveDetectionCategory)
	api.POST("/detection-categories/import", require("project_rule.manage"), h.importDetectionCategories)
	api.GET("/detection-categories/import/template", require("project_rule.manage"), h.detectionCategoryImportTemplate)
	api.POST("/detection-categories/import/preview", require("project_rule.manage"), h.previewDetectionCategoryImport)
	api.DELETE("/detection-categories/:category", require("project_rule.manage"), h.deleteDetectionCategory)
	api.GET("/split-overrides", require("project.read"), h.listSplitOverrides)
	api.POST("/split-overrides", require("project_rule.manage"), h.saveSplitOverride)
	api.DELETE("/split-overrides/:id", require("project_rule.manage"), h.deleteSplitOverride)
	api.POST("/service-items/:id/special-method-review", require("project.special_method.review"), h.reviewSpecialMethod)
	// 报告推进到"已归档"才需要 project.report.archive；现场执行角色不应顺带获得归档权。
	// 路由层只做粗粒度放行：具体阶段权限（编制/审核/签发用 project.report.manage，
	// 归档用 project.report.archive）由应用层 reportPhasePermission 判定。
	// 缺 project.report.manage 会让质量管理员在路由层就被拦死，编制/审核/签发全部不可用。
	api.POST("/service-items/:id/report-status", requireAny("project.report.prepare", "project.report.review", "project.report.issue", "project.report.archive"), h.updateReportStatus)
	api.POST("/service-items/:id/report-status/manual", require("project.report.prepare"), h.advanceManualReportStatus)
	return router
}

// auditRequired 是审计中间件与默认就绪判定共用的必开口径（BIZ-XAPI-10）：
// PROJECT_AUDIT_REQUIRED 优先，兼容既有 PLATFORM_AUDIT_REQUIRED，其次生产环境。
// 非法显式值按失败关闭处理，避免拼写错误静默关闭审计拒绝。
func auditRequired() bool {
	return config.AuditRequiredFromEnvironment()
}

func requestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := strings.ToUpper(strings.TrimSpace(c.GetHeader("X-Request-ID")))
		if _, err := ulid.ParseStrict(id); err != nil {
			id = ulid.Make().String()
		}
		c.Request.Header.Set("X-Request-ID", id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

func loggedOut(c *gin.Context) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.String(http.StatusOK, `<!doctype html>
<html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>已退出 · 项目管理系统</title>
<style>body{display:grid;place-items:center;min-height:100vh;margin:0;font:16px system-ui;background:#f4f7fb;color:#172033}main{padding:40px;border:1px solid #dbe3ef;border-radius:16px;background:white;text-align:center;box-shadow:0 12px 32px #0f172a12}a{color:#2563eb}</style>
<main><h1>已安全退出</h1><p>项目管理系统本地会话已清除。</p><a href="./">重新进入项目管理系统</a></main></html>`)
}
func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 面向业务控制台的 JSON API 不渲染第三方内容，安全头按"尽可能收紧"配置：
		// 禁止被任何页面/iframe 内嵌，阻止嗅探、缓存与跨站引用链条。
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}

// securityFailures 在认证失败后记录全局安全事件。认证中间件 Abort 后 auditWrites
// 不再执行，因此必须放在 authenticate 之前；已认证的 403 仍由 auditWrites 记录。
func (h *Handler) securityFailures() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		status := c.Writer.Status()
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			return
		}
		if _, ok := c.Get("principal"); ok {
			return
		}
		reporter, ok := h.audit.(platform.SecurityReporter)
		if !ok {
			return
		}
		requestID := c.GetHeader("X-Request-ID")
		event := platform.SecurityEvent{
			EventID: ulid.Make().String(), OccurredAt: time.Now().UTC(),
			Action: "AUTHENTICATION_DENIED", Method: c.Request.Method, Path: c.Request.URL.Path,
			ClientIP: requestClientIP(c.Request), UserAgent: c.Request.UserAgent(),
			RequestID: requestID, Result: "DENIED", ReasonCode: strconv.Itoa(status), RiskLevel: "HIGH",
			Summary: "project management authentication failed",
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 2*time.Second)
		defer cancel()
		if err := reporter.ReportSecurity(ctx, event); err != nil {
			h.logger.Error("report security event failed", "error", err, "request_id", requestID, "status", status)
		}
	}
}

func (h *Handler) authenticate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.identity == nil {
			writeError(c, http.StatusServiceUnavailable, "PM_IDENTITY_UNAVAILABLE", "身份服务未配置")
			c.Abort()
			return
		}
		p, err := h.identity.Authenticate(c.Request.Context(), c.Request)
		if err != nil {
			if errors.Is(err, platform.ErrAuthorizationDenied) || errors.Is(err, platform.ErrInvalidAuthorization) {
				writeError(c, http.StatusForbidden, "PM_AUTHORIZATION_DENIED", "当前身份没有项目系统授权")
			} else if errors.Is(err, platform.ErrUnauthenticated) {
				writeError(c, http.StatusUnauthorized, "PM_UNAUTHENTICATED", "项目系统登录状态已失效")
			} else {
				h.logger.Error("authenticate request", "error", err)
				writeError(c, http.StatusServiceUnavailable, "PM_AUTHORIZATION_UNAVAILABLE", "授权服务暂不可用")
			}
			c.Abort()
			return
		}
		c.Set("principal", p)
		c.Next()
	}
}
func (h *Handler) listFailedAuditEvents(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	items, err := h.service.ListFailedAuditEvents(c.Request.Context(), principal(c), limit)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) retryFailedAuditEvent(c *gin.Context) {
	if err := h.service.RetryFailedAuditEvent(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"id": c.Param("id"), "status": "retry"})
}

func require(permission string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !principal(c).Has(permission) {
			writeError(c, http.StatusForbidden, "PM_FORBIDDEN", "当前用户没有执行此操作的权限")
			c.Abort()
			return
		}
		c.Next()
	}
}

// requireAny 允许持有任一列出的权限的角色访问。用于同一份数据被多个分配角色复用
// 的只读接口（例如服务项操作台读取基础平台人员目录）。
func requireAny(permissions ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := principal(c)
		for _, permission := range permissions {
			if p.Has(permission) {
				c.Next()
				return
			}
		}
		writeError(c, http.StatusForbidden, "PM_FORBIDDEN", "当前用户没有执行此操作的权限")
		c.Abort()
	}
}
func principal(c *gin.Context) platform.Principal {
	value, _ := c.Get("principal")
	p, _ := value.(platform.Principal)
	return p
}

// auditWrites 在业务 handler 完成后把写请求结果上报平台审计。
//
// 安全理由（SEC-D4b）：原实现对审计管道 失败时放行 —— reporter 为 nil 时直接放行，
// Report 失败只记一行 error（缺路由与请求 id），且从不拒绝请求；凭据失效或 ingest
// 故障时项目审批/回滚/报告推进等所有写入都没有审计且不可见。现在：
//  1. 上报失败一律 error 日志（含路由与请求 id）；
//  2. 强制审计模式（PLATFORM_AUDIT_REQUIRED 或 PLATFORM_ENVIRONMENT_CODE=prod）下：
//     - reporter 缺失 => 在执行业务 handler 之前就拒绝请求（503），不产生无审计的写；
//     - 写请求与敏感读（导出/下载/令牌签发，见 sensitiveRead）先缓冲响应，Report 成功
//     才提交给客户端；失败则丢弃业务响应并返回 503，保证“审计写不进去 ⇒ 客户端拿
//     不到成功”（AUD-2026-006：敏感读此前不缓冲，503 追加在已发出的数据之后，形同虚设）；
//     - 响应体超过 maxAuditBufferBytes 时降级为 直接透传写入 并记 Warn：数据照常
//     返回，审计失守只能靠日志追溯——避免把大体积导出整包压进内存。
//
// 非强制模式保持原有放行语义，仅补上可告警的错误日志。
func (h *Handler) auditWrites() gin.HandlerFunc {
	logger := h.logger
	if logger == nil {
		// 审计失败必须留下可检索的日志；logger 缺失时退回默认 logger，绝不静默。
		logger = slog.Default()
	}
	return func(c *gin.Context) {
		if skipAudit(c.Request.Method, c.Request.URL.Path) {
			c.Next()
			return
		}
		route := c.Request.Method + " " + c.Request.URL.Path
		requestID := c.GetHeader("X-Request-ID")
		if h.audit == nil {
			if !auditRequired() {
				// 非强制模式：审计按配置关闭，/healthz 与 /readyz 已暴露 disabled 状态。
				c.Next()
				return
			}
			logger.ErrorContext(c.Request.Context(), "audit reporter unavailable, rejecting request",
				"route", route,
				"request_id", requestID,
			)
			c.Abort()
			writeError(c, http.StatusServiceUnavailable, "PM_AUDIT_UNAVAILABLE", "审计服务不可用，操作已被拒绝")
			return
		}
		required := auditRequired()
		origWriter := c.Writer
		var buffered *auditBuffer
		// AUD-2026-006：强制审计模式下，除不安全方法外，敏感读（导出/下载/令牌签发）
		// 同样必须先缓冲后提交。此前敏感读的响应边生成边发往客户端，Report 失败时
		// 503 追加在已提交的响应之后，客户端早已拿到数据，“审计写不进 ⇒ 拿不到结果”
		// 对敏感读不成立。
		if required && (isUnsafeMethod(c.Request.Method) || sensitiveRead(c.Request.URL.Path)) {
			buffered = newAuditBuffer(origWriter)
			c.Writer = buffered
		}
		// handler panic 展平时先恢复真实 writer，外层 gin.Recovery 才能把 500 写出去；
		// 缓冲中的半成品响应被直接丢弃，不会被当成成功提交。
		defer func() { c.Writer = origWriter }()
		// 审计上下文必须在业务 handler 之前注入：事务内写审计（如历史导入）读的是
		// c.Request.Context() 里的 auditctx.Meta；此前在 c.Next() 之后才注入，导致
		// 这些审计缺少 actor/request_id/IP。
		p := principal(c)
		clientIP, ipSource := requestClientIP(c.Request), requestIPSource(c.Request)
		c.Request = c.Request.WithContext(auditctx.WithMeta(c.Request.Context(), auditctx.Meta{
			ClientIP: clientIP, IPSource: ipSource, RequestID: requestID, ActorID: p.UserID,
		}))
		c.Next()
		status := c.Writer.Status()
		if status == 0 {
			status = http.StatusOK
		}
		if buffered != nil && buffered.Degraded() {
			// 响应超过缓冲上限已降级为 直接透传写入：数据已在发送途中，审计失守时
			// 无法用 503 撤回，只能记 Warn 留下可追溯痕迹（内存安全优先于事后拒绝，
			// 否则大体积导出会把整包响应压进内存）。审计失败本身仍走下方 error 日志。
			logger.WarnContext(c.Request.Context(), "audit buffered response exceeded limit, flushed without audit gating",
				"route", route,
				"request_id", requestID,
				"limit_bytes", maxAuditBufferBytes,
				"response_bytes", buffered.Size(),
			)
		}
		// AUD-IP-2026：交付事件在业务事务内写审计时读同一份来源信息（已在上方注入）。
		event := platform.AuditEvent{ActorID: p.UserID, ActorName: p.DisplayName, Action: "PROJECT_MANAGEMENT:" + c.Request.Method + ":" + strings.ReplaceAll(strings.Trim(c.Request.URL.Path, "/"), "/", "."), ResourceType: auditResource(c.Request.URL.Path), ResourceID: c.Param("id"), RequestID: requestID, Result: auditResult(status), RiskLevel: auditRiskLevel(c.Request.Method, c.Request.URL.Path, status), ReasonCode: strconv.Itoa(status), ClientIP: clientIP, IPSource: ipSource}
		if err := h.audit.Report(c.Request.Context(), event); err != nil {
			logger.ErrorContext(c.Request.Context(), "report platform audit failed",
				"route", route,
				"request_id", requestID,
				"status", status,
				"error", err,
			)
			if required {
				if buffered != nil && buffered.Degraded() {
					// 超限降级后业务数据已经发给客户端，追加 503 既无法撤回数据，
					// 也会破坏已提交的响应语义；取舍是保内存上限 + 告警日志。
					return
				}
				// 强制审计模式：审计事件写入失败必须拒绝该请求，不能静默成功。
				c.Writer = origWriter
				writeError(c, http.StatusServiceUnavailable, "PM_AUDIT_WRITE_REJECTED", "审计记录写入失败，操作未被确认")
			}
			return
		}
		if buffered != nil {
			buffered.flushTo(origWriter)
		}
	}
}

// isUnsafeMethod 判定需要缓冲响应的不安全方法（写请求）；读请求不缓冲，
// 避免把导出下载整包压进内存。
func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// auditResult 区分成功、拒绝与失败：401/403 记为 DENIED，便于识别越权/未授权尝试。
func auditResult(status int) string {
	switch {
	case status >= 200 && status < 400:
		return "SUCCESS"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "DENIED"
	default:
		return "FAILURE"
	}
}

// auditRiskLevel 计算粗略风险等级，使敏感/破坏性/被拒绝操作能在审计查询中被筛出。
func auditRiskLevel(method, path string, status int) string {
	if status >= http.StatusInternalServerError {
		return "HIGH"
	}
	lowered := strings.ToLower(path)
	if method == http.MethodDelete || containsAnyAudit(lowered,
		"delete", "approval", "approve", "reject", "sign", "password", "credential",
		"secret", "permission", "role", "authorization", "admin") {
		return "HIGH"
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "MEDIUM"
	}
	return "LOW"
}

func containsAnyAudit(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

// skipAudit 跳过普通读请求；写请求和敏感读（下载/导出/令牌签发）仍会审计。
func skipAudit(method, path string) bool {
	// 会话活动心跳只推进空闲时间、没有业务副作用；按 /auth/me 同级处理，避免每秒级
	// 前端续期请求刷爆平台审计。
	if method == http.MethodPost && path == "/api/v1/auth/activity" {
		return true
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return !sensitiveRead(path)
	default:
		return false
	}
}

// sensitiveRead 识别会暴露数据的读操作（下载、导出、嵌入令牌签发）。
func sensitiveRead(path string) bool {
	lowered := strings.ToLower(path)
	return containsAnyAudit(lowered, "embed", "download", "export")
}

// 显式可信代理列表：只有列入该列表的直接对端才允许提供 X-Real-IP / X-Forwarded-For。
// 由组合根在启动时通过 ConfigureTrustedProxies 注入（默认仅回环）。
var trustedProxies atomic.Value

// ConfigureTrustedProxies 由组合根注入可信代理（CIDR 或单地址）。
func ConfigureTrustedProxies(values []string) {
	trustedProxies.Store(parseTrustedProxies(values))
}

func currentTrustedProxies() []netip.Prefix {
	if value, ok := trustedProxies.Load().([]netip.Prefix); ok {
		return value
	}
	return parseTrustedProxies(nil)
}

func parseTrustedProxies(values []string) []netip.Prefix {
	if len(values) == 0 {
		values = []string{"127.0.0.1/32", "::1/128"}
	}
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(value); err == nil {
			prefixes = append(prefixes, prefix)
			continue
		}
		if address, err := netip.ParseAddr(value); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(address, address.BitLen()))
		}
	}
	return prefixes
}

func trustedProxyPeer(remoteAddr string) bool {
	peer := peerAddress(remoteAddr)
	if peer == "" {
		return false
	}
	address, err := netip.ParseAddr(peer)
	if err != nil {
		return false
	}
	for _, prefix := range currentTrustedProxies() {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

// resolveClientIP 返回本次请求的操作地址与来源（DIRECT / TRUSTED_PROXY / UNKNOWN）。
func resolveClientIP(request *http.Request) (string, string) {
	if request == nil {
		return "", "UNKNOWN"
	}
	peer := peerAddress(request.RemoteAddr)
	if peer == "" {
		return "", "UNKNOWN"
	}
	if !trustedProxyPeer(request.RemoteAddr) {
		return peer, "DIRECT"
	}
	if ip := clientIPAddress(request.Header.Get("X-Real-IP")); ip != nil {
		if value := ip.String(); value != peer {
			return value, "TRUSTED_PROXY"
		}
	}
	values := strings.Split(request.Header.Get("X-Forwarded-For"), ",")
	for index := len(values) - 1; index >= 0; index-- {
		ip := clientIPAddress(values[index])
		if ip == nil {
			continue
		}
		value := ip.String()
		if trustedProxyPeer(value) {
			continue
		}
		if value != peer {
			return value, "TRUSTED_PROXY"
		}
	}
	return peer, "DIRECT"
}

func requestClientIP(request *http.Request) string {
	clientIP, _ := resolveClientIP(request)
	return clientIP
}

func requestIPSource(request *http.Request) string {
	_, source := resolveClientIP(request)
	return source
}

func peerAddress(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	address, err := netip.ParseAddr(host)
	if err != nil || address.IsUnspecified() || address.IsMulticast() {
		return ""
	}
	return address.String()
}

func publicClientIP(value string) *netip.Addr { return clientIPAddress(value) }

// clientIPAddress 接受任意合法单播地址（含办公网/VPN/回环）。
// AUD-IP-2026：按地址段过滤会把真实办公网地址丢掉；是否可信由获取链路决定。
func clientIPAddress(value string) *netip.Addr {
	addr, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil || addr.IsUnspecified() || addr.IsMulticast() {
		return nil
	}
	return &addr
}

func auditResource(path string) string {
	if strings.Contains(path, "service-items") {
		return "SERVICE_ITEM"
	}
	if strings.Contains(path, "rules") {
		return "PROJECT_RULE"
	}
	return "PROJECT"
}

func (h *Handler) me(c *gin.Context) {
	p := principal(c)
	permissions := []string{}
	for code, granted := range p.Permissions {
		if granted {
			permissions = append(permissions, code)
		}
	}
	sort.Strings(permissions)
	data := map[string]any{"tenant_id": p.TenantID, "identity_id": p.IdentityID, "person_id": p.PersonID, "user_id": p.UserID, "display_name": p.DisplayName, "username": p.Username, "roles": p.Roles, "permissions": permissions, "data_scopes": p.DataScopes, "authorization_revision": p.AuthorizationRevision, "authz_revision": p.AuthorizationRevision, "catalog_version": p.CatalogVersion}
	// 追加字段向后兼容：拿不到会话状态时仍返回既有主体字段，不改变原校验语义。
	if h.sessionActivity != nil {
		if status, err := h.sessionActivity.SessionIdleStatus(c.Request.Context(), c.Request); err == nil {
			for key, value := range idleStatusData(status) {
				data[key] = value
			}
		}
	}
	writeData(c, http.StatusOK, data)
}

// activity 是浏览器显式交互续期入口（鼠标/键盘等真实操作触发的前端节流调用）。
// 只有当前会话仍满足绝对与空闲期限时才推进 last_interactive_at；无效会话返回 401，
// 已过期会话不会因为调用本接口而复活。
func (h *Handler) activity(c *gin.Context) {
	if h.sessionActivity == nil {
		writeError(c, http.StatusServiceUnavailable, "PM_IDENTITY_UNAVAILABLE", "身份服务未配置")
		return
	}
	status, err := h.sessionActivity.TouchSessionActivity(c.Request.Context(), c.Request)
	if err != nil {
		if errors.Is(err, platform.ErrUnauthenticated) {
			writeError(c, http.StatusUnauthorized, "PM_UNAUTHENTICATED", "项目系统登录状态已失效")
			return
		}
		if h.logger != nil {
			h.logger.Error("touch session activity", "error", err)
		}
		writeError(c, http.StatusServiceUnavailable, "PM_AUTHORIZATION_UNAVAILABLE", "授权服务暂不可用")
		return
	}
	writeData(c, http.StatusOK, idleStatusData(status))
}

// idleStatusData 渲染统一会话契约字段；毫秒剩余量始终为非负整数。
func idleStatusData(status platform.SessionIdleStatus) map[string]any {
	return map[string]any{
		"idle_timeout_seconds": int64(status.IdleTimeout / time.Second),
		"idle_remaining_ms":    status.IdleRemaining.Milliseconds(),
	}
}

// navigation 下发当前角色和已授权的工作台入口。
// 参数：c 为已校验项目读取权限的请求。
// 返回值：无；写入服务端确定的栏目和授权版本。
func (h *Handler) navigation(c *gin.Context) {
	p := principal(c)
	sections := approvalNavigationSections(navigationSections(p.Roles), p, h.service.NativeEnabled)
	writeData(c, http.StatusOK, map[string]any{
		"roles":                  p.Roles,
		"sections":               sections,
		"default_section":        sections[0],
		"authorization_revision": p.AuthorizationRevision,
		"catalog_version":        p.CatalogVersion,
	})
}

// roleCatalog 下发本应用的角色目录，供字段级权限等「按角色配置」的界面渲染下拉选项。
// 与 /navigation 的 roles（当前主体的有效角色）不同，这里是全量角色定义：角色码写错既不会
// 被规则接口拒绝、也永远不会命中任何主体，所以选项必须来自服务端清单而不是前端硬编码。
func (h *Handler) roleCatalog(c *gin.Context) {
	roles, err := platform.RoleCatalog()
	if err != nil {
		h.logger.Error("load project role catalog", "error", err)
		writeError(c, http.StatusInternalServerError, "PM_INTERNAL", "角色目录不可用")
		return
	}
	writeData(c, http.StatusOK, map[string]any{"roles": roles, "catalog_version": principal(c).CatalogVersion})
}

// ruleConfigurationCatalog 下发规则运行时真正支持的事件和服务项状态。
// 选项与校验共用 application 包中的同一目录，避免前端下拉与后端执行口径漂移。
func (h *Handler) ruleConfigurationCatalog(c *gin.Context) {
	automationTriggers, slaStatuses := application.RuleConfigurationCatalog()
	writeData(c, http.StatusOK, map[string]any{
		"automation_triggers": automationTriggers,
		"sla_statuses":        slaStatuses,
	})
}

// allNavigationSections 是本子系统前端已实现的全部工作区栏目，顺序与页面分组一致。
var allNavigationSections = []string{
	"dashboard", "monitoring",
	"projects", "decomposition",
	"allocation", "inbox", "approvals", "planning", "preparation", "qualifications", "equipment", "resource-usage", "assignments", "methods",
	"implementation", "exceptions", "standards", "reports",
	"split-rules", "warning-rules", "automations", "permissions", "sla", "capability-codes",
	"notifications",
}

// navigationSections 用途：提供岗位工作区与集中资源台账入口，不改变默认页或接口授权。
// 参数：roles 为当前已确认的项目岗位角色。
// 返回值：去重后的栏目清单，未知岗位保留原最小入口。
func navigationSections(roles []string) []string {
	profiles := map[string][]string{
		// 拥有全部应用权限的管理员必须看到完整功能模块，而不是只有配置页。
		"admin":        allNavigationSections,
		"system_admin": allNavigationSections,
		// 各业务角色只看与本职责相关的栏目；服务端仍是最终授权边界。
		"business_admin": {"projects", "decomposition", "allocation"},
		// inbox 是「已指派团队负责人但尚未配齐项目经理/工程师」的待办队列，
		// 归团队负责人处理；此前它只存在于 allNavigationSections，任何业务角色都看不到。
		"team_lead": {"projects", "allocation", "inbox", "approvals", "assignments", "implementation", "exceptions", "resource-usage"},
		// 报告归档权限只授予技术总监与质量管理员；两者必须同时能看到 reports 栏目，
		// 否则报告永远停在「已签发」，项目也到不了「已完成」终态。
		"technical_director": {"dashboard", "monitoring", "projects", "allocation", "inbox", "approvals", "qualifications", "methods", "exceptions", "standards", "reports", "capability-codes", "warning-rules", "automations", "permissions", "sla", "resource-usage"},
		"project_manager":    {"dashboard", "monitoring", "projects", "approvals", "planning", "preparation", "assignments", "implementation", "reports", "resource-usage"},
		// 设备管理员维护设备与共用的资质/能力编码目录，不暴露其它规则配置。
		// equipment 放在首位，使其成为该角色的默认工作区。
		"device_admin": {"equipment", "qualifications", "capability-codes", "resource-usage"},
		// 质量管理员只进入「现场实施」分组：跟踪实施、评审异常、评估标准变更并审核报告。
		// 项目列表和系统配置不属于该岗位工作台。
		"quality_manager": {"implementation", "exceptions", "standards", "reports", "resource-usage"},
		"engineer":        {"projects", "implementation", "exceptions", "resource-usage"},
		// 渗透测试工程师不持有 project.implementation.plan（该权限按职责矩阵只授予项目经理），
		// 因此不能看到 planning：那里是实施计划与设备清单的录入表单，能填却没有提交按钮。
		"penetration_engineer": {"projects", "implementation", "exceptions", "resource-usage"},
	}
	seen := map[string]bool{}
	sections := make([]string, 0, len(allNavigationSections))
	for _, role := range roles {
		for _, section := range profiles[strings.ToLower(strings.TrimSpace(role))] {
			if !seen[section] {
				seen[section] = true
				sections = append(sections, section)
			}
		}
	}
	if len(sections) == 0 {
		// 未知角色获得最小权限的只读入口；端点
		// 授权仍是最终执行边界。
		return []string{"dashboard", "projects", "notifications"}
	}
	if !seen["notifications"] {
		sections = append(sections, "notifications")
	}
	return sections
}
func (h *Handler) dashboard(c *gin.Context) {
	currentPrincipal := principal(c)
	item, err := h.service.Dashboard(c.Request.Context(), currentPrincipal)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	// 回显经过验签的租户，供聚合端拒绝跨租户或错误路由的响应。
	item.TenantID = currentPrincipal.TenantID
	writeData(c, http.StatusOK, item)
}
func (h *Handler) listProjects(c *gin.Context) {
	// 分页必须由调用方显式传正数 page_size；省略即返回全部行（既有契约，P0 回退）。
	query, err := pageParams(c)
	if err != nil {
		writeError(c, http.StatusUnprocessableEntity, "PM_VALIDATION_ERROR", "分页参数不合法")
		return
	}
	// report_stage 是新增的项目级报告阶段筛选：大小写不敏感，只接受 6 个报告阶段码，
	// 非法值由应用层返回 422。既有 status 参数保持宽松（刻意不对称，见
	// application.normalizeReportStageFilter）。两个筛选 AND 组合，共用同一个聚合 join。
	items, total, err := h.service.ListProjectsPage(c.Request.Context(), principal(c), domain.ProjectListQuery{
		Keyword: c.Query("q"), Status: c.Query("status"), ReportStage: c.Query("report_stage"),
		Page: query.Page, PageSize: query.PageSize,
	})
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, items, total, query)
}
func (h *Handler) monitorProjects(c *gin.Context) {
	page, err := pageParams(c)
	if err != nil {
		writeError(c, http.StatusUnprocessableEntity, "PM_VALIDATION_ERROR", "分页参数不合法")
		return
	}
	// 监控快照不是列表快照入口：all 模式只给项目/服务项/设备列表使用，
	// 这里显式拒绝而不是把 500 行悄悄降级成监控自己的单页上限。
	if page.All {
		writeError(c, http.StatusUnprocessableEntity, "PM_VALIDATION_ERROR", "监控快照不支持 all 参数")
		return
	}
	truthy := func(value string) bool { return value == "1" || strings.EqualFold(value, "true") }
	result, err := h.service.MonitorProjects(c.Request.Context(), principal(c), domain.ProjectMonitoringQuery{
		Page: page.Page, PageSize: page.PageSize, Keyword: c.Query("q"), Status: c.Query("status"), ReportStage: c.Query("report_stage"),
		Customer: c.Query("customer"), Category: c.Query("category"), Team: c.Query("team"),
		ProjectManagerID: c.Query("project_manager_id"), RiskOnly: truthy(c.Query("risk")),
		SLAOnly: truthy(c.Query("sla")), ConflictOnly: truthy(c.Query("conflict")),
		DueFrom: c.Query("due_from"), DueTo: c.Query("due_to"),
	})
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}
func (h *Handler) getProject(c *gin.Context) {
	item, err := h.service.GetProject(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}
func (h *Handler) listSupplementContracts(c *gin.Context) {
	limit, err := optionalPositiveInt(c.Query("limit"))
	if err != nil || limit > 200 {
		writeServiceError(c, application.ValidationError("合同查询数量必须在 1 到 200 之间"))
		return
	}
	if limit == 0 {
		limit = 200
	}
	items, err := h.service.ListSupplementContracts(c.Request.Context(), principal(c), c.Param("id"), limit)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

func (h *Handler) listApprovedContracts(c *gin.Context) {
	limit, err := optionalPositiveInt(c.Query("limit"))
	if err != nil || limit > 200 {
		writeServiceError(c, application.ValidationError("合同查询数量必须在 1 到 200 之间"))
		return
	}
	if limit == 0 {
		limit = 200
	}
	items, err := h.service.ListApprovedContracts(c.Request.Context(), principal(c), limit)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

// searchApprovedContractOptions 返回可按关键字跨页搜索的已审批合同选项。
// 参数：keyword 去空白且不超过 100 字符；after_id 为上一页返回的游标；
// limit 默认 50、上限 100（旧 /approved-contracts 仍保持 200 上限不变）。
// 返回值：{contracts, next_after_id}，next_after_id 为空表示没有更多。
func (h *Handler) searchApprovedContractOptions(c *gin.Context) {
	limit, err := optionalPositiveInt(c.Query("limit"))
	if err != nil || limit > 100 {
		writeServiceError(c, application.ValidationError("合同查询数量必须在 1 到 100 之间"))
		return
	}
	if limit == 0 {
		limit = 50
	}
	keyword := strings.TrimSpace(c.Query("keyword"))
	if utf8.RuneCountInString(keyword) > 100 {
		writeServiceError(c, application.ValidationError("搜索关键字不能超过 100 个字符"))
		return
	}
	items, nextAfterID, err := h.service.SearchAvailableApprovedContracts(c.Request.Context(), principal(c), keyword, strings.TrimSpace(c.Query("after_id")), limit)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	if items == nil {
		items = []platform.ApprovedContract{}
	}
	writeData(c, http.StatusOK, map[string]any{"contracts": items, "next_after_id": nextAfterID})
}

func (h *Handler) listApprovedContractServiceItems(c *gin.Context) {
	catalog, err := h.service.ListApprovedContractServiceItems(c.Request.Context(), principal(c), c.Param("contractID"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, catalog)
}

// createProject 依据审批合同和权威服务项建立合同来源项目。
// 参数：c 为具备 project.create 权限的用户请求。
// 返回值：无；输出项目或业务错误。
func (h *Handler) createProject(c *gin.Context) {
	var request struct {
		domain.Project
		ContractID   string                   `json:"contract_id"`
		ServiceItems []domain.ContractService `json:"service_items"`
	}
	if !decode(c, &request) {
		return
	}
	if request.SourceKind != "" && request.SourceKind != "CONTRACT" {
		writeServiceError(c, application.ValidationError("合同建项入口不接受其他项目来源"))
		return
	}
	if strings.TrimSpace(request.ContractID) == "" {
		writeServiceError(c, application.ValidationError("请选择已通过审批的合同"))
		return
	}
	request.Project.ContractID = strings.TrimSpace(request.ContractID)
	// 合同编号、客户与版本由应用层按 contract_id 向合同管理系统重新读取，绝不
	// 接受浏览器提供的快照值。这里清空兼容请求中可能残留的旧字段，明确安全边界。
	request.Project.Contract = ""
	request.Project.ContractVersion = ""
	request.Project.Customer = ""
	request.Project.CustomerID = ""
	item, err := h.service.CreateProjectWithServiceItems(c.Request.Context(), principal(c), request.Project, request.ServiceItems)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, item)
}

// activateContract 接收合同服务投递的合同生效事件（机器入口 /internal/v1）。
// 该路径的载荷来自经机器令牌验证的合同管理系统，属于可信投递：合同号、客户与
// 服务项由合同服务权威生成，因此按既有语义落库。浏览器会话不得到达这里。
// 参数：c 为通过授权的HTTP上下文。
// 返回值：无；响应项目或业务错误。
func (h *Handler) activateContract(c *gin.Context) {
	var input domain.ContractActivation
	if !decode(c, &input) {
		return
	}
	item, err := h.service.ActivateContract(c.Request.Context(), principal(c), input)
	if err != nil {
		writeContractImportError(c, err)
		return
	}
	writeData(c, http.StatusCreated, item)
}

// activateContractFromUser 接收用户会话建项（/api/v1）。
// 请求体只能提供 contract_id、所选 source_id、现场补充字段与 effective_at；合同号、
// 客户、客户 ID、合同版本与服务项归类由应用层回读合同服务重建（BIZ-PROJECT-01）。
// 参数：c 为通过授权的HTTP上下文。
// 返回值：无；响应项目或业务错误。
func (h *Handler) activateContractFromUser(c *gin.Context) {
	var input domain.ContractActivation
	if !decode(c, &input) {
		return
	}
	item, err := h.service.ActivateContractFromUser(c.Request.Context(), principal(c), input)
	if err != nil {
		writeContractImportError(c, err)
		return
	}
	writeData(c, http.StatusCreated, item)
}
func (h *Handler) adjustDecomposition(c *gin.Context) {
	var input domain.DecompositionAdjustmentInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.AdjustDecomposition(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	h.writeProjectStatus(c, http.StatusAccepted, c.Param("id"))
}
func (h *Handler) closeSupplement(c *gin.Context) {
	var input domain.SupplementClosureInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.CloseSupplement(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	h.writeProjectStatus(c, http.StatusOK, c.Param("id"))
}
func (h *Handler) listDeliveryEvents(c *gin.Context) {
	items, err := h.service.ListDeliveryEvents(c.Request.Context(), principal(c), c.Query("project_id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}
func (h *Handler) listSlaOverdue(c *gin.Context) {
	items, err := h.service.ListSlaOverdue(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}
func (h *Handler) completeServiceItemField(c *gin.Context) {
	var input domain.FieldCompletionInput
	// 旧客户端发送空 POST 请求体。保持该传输结构有效，
	// 同时在证据不完整时接受新的确认载荷。
	if err := c.ShouldBindJSON(&input); err != nil && !errors.Is(err, io.EOF) {
		writeError(c, http.StatusBadRequest, "PM_INVALID_JSON", "请求内容不合法")
		return
	}
	if err := h.service.CompleteServiceItemField(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "现场实施完成"})
}

// getServiceItemFieldEvidence 返回服务项的现场证据完整性判定与已具备的证据明细。
// 判定口径由服务端按该服务项的完整事件流计算，前端的缺项展示与完成门禁都只消费它。
func (h *Handler) getServiceItemFieldEvidence(c *gin.Context) {
	evidence, err := h.service.ServiceItemFieldEvidence(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, evidence)
}

// writeProjectStatus 返回项目的唯一派生状态，避免写接口另起一套状态词汇。
func (h *Handler) writeProjectStatus(c *gin.Context, code int, projectID string) {
	project, err := h.service.GetProject(c.Request.Context(), principal(c), projectID)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, code, map[string]string{"status": project.Status})
}

// listServiceItems 返回授权分页、工作区快照或精确编号所指向的服务项。
// 参数：c 为项目读取请求，含可选项目与服务项编号。
// 返回值：无；分页、单条读取及错误复用原响应契约。
func (h *Handler) listServiceItems(c *gin.Context) {
	// 与 /projects 同一契约：省略 page_size 返回全部服务项，显式正数才分页。
	query, err := pageParams(c)
	if err != nil {
		writeError(c, http.StatusUnprocessableEntity, "PM_VALIDATION_ERROR", "分页参数不合法")
		return
	}
	if ids, present := c.GetQueryArray("service_item_id"); present {
		h.readServiceItemByID(c, query, ids)
		return
	}
	items, total, err := h.service.ListServiceItemsPage(c.Request.Context(), principal(c), c.Query("project_id"), query.Page, query.PageSize)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, items, total, query)
}

func (h *Handler) listReportRevisions(c *gin.Context) {
	items, err := h.service.ListReportRevisions(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

const penetrationEngineerUsernameRoute = "/service-items/:id/penetration-work-package/engineer-by-username"

func idempotencyKey(c *gin.Context) string {
	return strings.TrimSpace(c.GetHeader("Idempotency-Key"))
}

func (h *Handler) getPenetrationWorkPackage(c *gin.Context) {
	item, err := h.service.GetPenetrationWorkPackage(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

// findPenetrationEngineerByUsername 返回当前专项可指派的账号对应人员。
// 参数：c 为已认证请求，路由指定服务项，查询参数指定登录用户名。
// 返回值：无；响应中的 user_id 为空表示没有匹配的合格人员。
func (h *Handler) findPenetrationEngineerByUsername(c *gin.Context) {
	userID, err := h.service.FindPenetrationEngineerByUsername(
		c.Request.Context(), principal(c), c.Param("id"), c.Query("username"),
	)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, gin.H{"user_id": userID})
}

func (h *Handler) ensurePenetrationWorkPackage(c *gin.Context) {
	var input domain.EnsurePenetrationWorkPackageInput
	if !decode(c, &input) {
		return
	}
	input.IdempotencyKey = idempotencyKey(c)
	item, err := h.service.EnsurePenetrationWorkPackage(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) savePenetrationDecision(c *gin.Context) {
	var input domain.PenetrationDecisionInput
	if !decode(c, &input) {
		return
	}
	input.IdempotencyKey = idempotencyKey(c)
	item, err := h.service.SavePenetrationDecision(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) savePenetrationPlan(c *gin.Context) {
	var input domain.PenetrationPlanInput
	if !decode(c, &input) {
		return
	}
	input.IdempotencyKey = idempotencyKey(c)
	item, err := h.service.SavePenetrationPlan(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) advancePenetrationExecution(c *gin.Context) {
	var input domain.PenetrationExecutionInput
	if !decode(c, &input) {
		return
	}
	input.IdempotencyKey = idempotencyKey(c)
	item, err := h.service.AdvancePenetrationExecution(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) listPenetrationReportRevisions(c *gin.Context) {
	items, err := h.service.ListPenetrationReportRevisions(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

func (h *Handler) registerPenetrationReportArtifact(c *gin.Context) {
	var input domain.PenetrationReportArtifactInput
	if !decode(c, &input) {
		return
	}
	input.IdempotencyKey = idempotencyKey(c)
	item, err := h.service.RegisterPenetrationReportArtifact(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) advancePenetrationReport(c *gin.Context) {
	var input domain.PenetrationReportStatusInput
	if !decode(c, &input) {
		return
	}
	input.IdempotencyKey = idempotencyKey(c)
	item, err := h.service.AdvancePenetrationReport(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) registerReportArtifact(c *gin.Context) {
	revision, err := strconv.ParseUint(c.Param("revision"), 10, 64)
	if err != nil {
		writeServiceError(c, application.ValidationError("报告版本号不正确"))
		return
	}
	var input domain.ReportArtifactInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.RegisterReportArtifact(c.Request.Context(), principal(c), c.Param("id"), revision, input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "registered"})
}

func (h *Handler) uploadEvidence(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 21<<20)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		writeServiceError(c, application.ValidationError("请选择证据文件"))
		return
	}
	defer file.Close()
	kind := c.PostForm("kind")
	artifact, err := h.service.UploadEvidence(c.Request.Context(), principal(c), c.Param("id"), kind, c.GetHeader("X-Request-ID"), header.Filename, header.Header.Get("Content-Type"), file)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, artifact)
}

// listPersonnel 把基础平台负责人目录代理给服务项操作台，前端据此渲染人员下拉框，
// 不再要求业务用户手工填写平台用户 ID。role_code 可重复或用逗号分隔，按应用角色
// 过滤候选人（团队负责人/项目经理/工程师）；role_origin 进一步限定角色授权来源
// （TEMPLATE 表示岗位授权模板产生的人），过滤规则由平台按有效授权判定。
func (h *Handler) listPersonnel(c *gin.Context) {
	page, err := optionalPositiveInt(c.Query("page"))
	if err != nil {
		writeServiceError(c, application.ErrValidation)
		return
	}
	pageSize, err := optionalPositiveInt(c.Query("page_size"))
	if err != nil || pageSize > 50 {
		writeServiceError(c, application.ErrValidation)
		return
	}
	result, err := h.service.ListPersonnel(c.Request.Context(), principal(c), c.Query("keyword"), c.Query("user_id"), queryRepeatedValues(c, "role_code"), queryRepeatedValues(c, "role_origin"), page, pageSize)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}

// listQualifiedPersonnel 返回项目 PERSON 资质台账与
// 请求的有效平台项目角色的交集。
func (h *Handler) listQualifiedPersonnel(c *gin.Context) {
	page, err := optionalPositiveInt(c.Query("page"))
	if err != nil {
		writeServiceError(c, application.ErrValidation)
		return
	}
	pageSize, err := optionalPositiveInt(c.Query("page_size"))
	if err != nil || pageSize > 50 {
		writeServiceError(c, application.ErrValidation)
		return
	}
	result, err := h.service.ListQualifiedPersonnel(c.Request.Context(), principal(c), c.Query("role_code"), c.Query("keyword"), page, pageSize)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}

// queryRepeatedValues 归一化过滤参数，同时接受重复参数与逗号分隔两种写法。
// 取值合法性由平台按调用应用校验，这里只做拆分和去空，不维护子系统侧的取值白名单。
func queryRepeatedValues(c *gin.Context, key string) []string {
	raw := c.QueryArray(key)
	values := make([]string, 0, len(raw))
	for _, value := range raw {
		for _, item := range strings.Split(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				values = append(values, item)
			}
		}
	}
	return values
}

// resolvePersonnelNames 批量解析人员显示名。user_ids 为逗号分隔的平台 user_id，
// 单次上限由应用层约束；解析不到的 ID 不会出现在结果中，由前端回落到占位文案。
func (h *Handler) resolvePersonnelNames(c *gin.Context) {
	names, err := h.service.ResolvePersonnelNames(c.Request.Context(), principal(c), strings.Split(c.Query("user_ids"), ","))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]any{"names": names})
}

// 列表接口的分页边界。
//
// 默认不分页（P0 契约回退）：省略 page_size、或显式传 <=0 的 page_size 时返回全部行，
// 这是项目/服务项/设备列表的既有契约——前端（含 assignment.js 的二次读回）仍按
// "不传 page_size 即完整集合"调用，默认收敛成 20 行会让三个列表静默截断、二次读回
// 误报 409。分页只在调用方显式传正数 page_size 时才生效。
// 显式 all 快照模式独立保留，另有上限；它与 page/page_size 互斥。
const (
	// maximumPageSize 是显式分页时的单页上限，避免客户端用超大 page_size 拉爆响应。
	maximumPageSize = 200
	// maximumPageNumber 是显式分页时的 page 上限，防止超大页码把偏移量算成天文数字。
	// 不分页时 page 无意义，不做该校验（与回退前的历史行为一致）。
	maximumPageNumber = 100000
	// maximumSnapshotRows 是 all 快照模式单次返回的行数上限；超出部分靠 truncated 提示。
	maximumSnapshotRows = 500
)

// PageEnvelope 是列表接口的统一分页响应。items 为本页行、total 为过滤后的总数，
// 显式分页时返回 page/page_size 供前端渲染分页控件。
//
// 未分页（未传或传 <=0 的 page_size）时 items 就是完整集合，envelope 沿用改动前的
// 兼容语义：page=1、page_size=len(items)、total=len(items)。
//
// truncated 只在 all 快照模式下可能为 true：它表示 total（过滤后总数）大于本次
// 实际返回的 items 行数，调用方拿到的是被 maximumSnapshotRows 截断的不完整集合。
// 普通分页与全量返回永远为 false：分页语义下"本页少于 total"是正常现象，不是截断。
type PageEnvelope struct {
	Items     any  `json:"items"`
	Total     int  `json:"total"`
	Page      int  `json:"page"`
	PageSize  int  `json:"page_size"`
	Truncated bool `json:"truncated"`
}

// pageQuery 是一次列表请求解析后的分页/快照参数。
//
// PageSize<=0 表示不分页（返回全部行），此时 Page 归一化为 1 且不参与切片。
// All 为 true 时表示显式快照模式：Page/PageSize 由服务端固定为第一页与
// maximumSnapshotRows，调用方传入的 page/page_size 已被拒绝（语义歧义直接 422，
// 不静默忽略）。
type pageQuery struct {
	Page     int
	PageSize int
	All      bool
}

// pageParams 解析列表接口的分页参数。
//
// 契约：
//   - 省略 page_size（或显式传 0/负数）→ 不分页，PageSize=0，调用方返回全部行；
//     这是前端与下拉数据源依赖的既有语义，分页必须显式传正数才生效；
//   - 省略 page → 1；page 必须是正整数，page 超过 maximumPageNumber 只在
//     显式分页时校验（422），不分页时 page 无意义；
//   - 显式正数 page_size 收敛到 maximumPageSize；
//   - page_size 非数字一律 422，不把明显写错的请求悄悄当成"返回全部"；
//   - all 只接受 "1"/"true"（大小写不敏感），其他非空值一律校验错误；
//   - all 模式与 page/page_size 互斥：同时出现即校验错误，避免"到底按哪个生效"的歧义。
func pageParams(c *gin.Context) (pageQuery, error) {
	all, err := parseSnapshotFlag(c.Query("all"))
	if err != nil {
		return pageQuery{}, err
	}
	rawPage, rawPageSize := c.Query("page"), c.Query("page_size")
	if all {
		if rawPage != "" || rawPageSize != "" {
			return pageQuery{}, application.ErrValidation
		}
		return pageQuery{Page: 1, PageSize: maximumSnapshotRows, All: true}, nil
	}
	page, err := optionalPositiveInt(rawPage)
	if err != nil {
		return pageQuery{}, err
	}
	pageSize, err := optionalPageSize(rawPageSize)
	if err != nil {
		return pageQuery{}, err
	}
	if pageSize <= 0 {
		// 不分页：page 不参与切片，归一化为 1，也不做 page 上界校验。
		return pageQuery{Page: 1}, nil
	}
	if page <= 0 {
		page = 1
	}
	if page > maximumPageNumber {
		return pageQuery{}, application.ErrValidation
	}
	if pageSize > maximumPageSize {
		pageSize = maximumPageSize
	}
	return pageQuery{Page: page, PageSize: pageSize}, nil
}

// optionalPageSize 解析 page_size：缺省、空白或 <=0 都表示"不分页/返回全部行"，
// 返回 0；非数字仍然返回校验错误（422）。与 optionalPositiveInt 的差别只在
// "0 与负数不是错误"——页面大小的 0 在本接口是既有的"不分页"信号。
func optionalPageSize(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, application.ErrValidation
	}
	if parsed <= 0 {
		return 0, nil
	}
	return parsed, nil
}

// parseSnapshotFlag 解析 all 快照开关：空串表示关闭，只接受 "1"/"true"（忽略大小写
// 与首尾空白）。"all=0"/"all=yes" 这类含糊输入必须报错，不能被默默当成某一种语义。
func parseSnapshotFlag(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, application.ErrValidation
	}
}

// writePage 输出统一分页响应。项目与服务项列表的分页与计数已下推仓储层
// （SQL COUNT + LIMIT/OFFSET，AUD-2026-028），items 即本页数据、total 为过滤后的
// 总数；派生状态筛选由 SQL 与 Go 侧同一口径完成，这里不再二次切片。
//
// page_size<=0 表示不分页：items 即完整集合，envelope 沿用回退前的兼容语义
// （page=1、page_size=len(items)、total=len(items)），truncated 恒为 false。
// all 快照模式下 page/page_size 回显服务端实际生效值（1 / maximumSnapshotRows），
// truncated 说明返回集合是否被上限截断。
func writePage[T any](c *gin.Context, items []T, total int, query pageQuery) {
	if query.PageSize <= 0 {
		// 不分页时返回的就是全部行，总数以实际切片长度为准，与回退前一致。
		writeData(c, http.StatusOK, PageEnvelope{Items: items, Total: len(items), Page: 1, PageSize: len(items)})
		return
	}
	page := query.Page
	if page <= 0 {
		page = 1
	}
	writeData(c, http.StatusOK, PageEnvelope{
		Items: items, Total: total, Page: page, PageSize: query.PageSize,
		Truncated: query.All && total > len(items),
	})
}

// pageSlice 在内存中对全量切片分页（仅限尚未下推分页的列表，如设备台账），
// 语义与 writePage 一致：pageSize<=0 表示不分页、原样返回全部行；page 归位到 1，
// 越界页返回空切片。
func pageSlice[T any](items []T, page, pageSize int) ([]T, int) {
	total := len(items)
	if pageSize <= 0 {
		return items, total
	}
	if page <= 0 {
		page = 1
	}
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return items[start:end], total
}

func optionalPositiveInt(value string) (int, error) {
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, application.ErrValidation
	}
	return parsed, nil
}
func (h *Handler) confirmServiceItems(c *gin.Context) {
	var input struct {
		IDs []string `json:"ids"`
	}
	if !decode(c, &input) {
		return
	}
	items, err := h.service.ConfirmServiceItems(c.Request.Context(), principal(c), input.IDs)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}
func (h *Handler) assignTeam(c *gin.Context) {
	var input domain.TeamAssignmentInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.AssignTeam(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "TEAM_ASSIGNED"})
}
func (h *Handler) assignExecutionTeam(c *gin.Context) {
	var input domain.ExecutionAssignmentInput
	if !decode(c, &input) {
		return
	}
	result, err := h.service.AssignExecutionTeam(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}
func (h *Handler) revokeTeamAssignment(c *gin.Context) {
	var input domain.AssignmentRevokeInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.RevokeTeamAssignment(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "TEAM_ASSIGNMENT_REVOKED"})
}

func (h *Handler) returnToDecomposition(c *gin.Context) {
	var input domain.AssignmentRevokeInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.ReturnToDecomposition(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": application.EventDecompositionReturned})
}
func (h *Handler) revokeExecutionAssignment(c *gin.Context) {
	var input domain.AssignmentRevokeInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.RevokeExecutionAssignment(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "EXECUTION_ASSIGNMENT_REVOKED"})
}
func (h *Handler) planImplementation(c *gin.Context) {
	var input domain.ImplementationPlanInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.PlanImplementation(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "待实施"})
}
func (h *Handler) startPreparation(c *gin.Context) {
	var input domain.PreparationInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.StartPreparation(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusAccepted, map[string]string{"status": "实施准备中"})
}
func (h *Handler) revokeImplementationPlan(c *gin.Context) {
	var input domain.PhaseRevokeInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.RevokeImplementationPlan(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "待分配"})
}
func (h *Handler) revokePreparation(c *gin.Context) {
	var input domain.PhaseRevokeInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.RevokePreparation(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "待实施"})
}

// returnFieldToPreparation 处理现场实施直退并返回服务项最新阶段。
// 参数：c 为已认证并通过写入门禁的直退请求。
// 返回值：无；写入新的阶段或服务错误。
func (h *Handler) returnFieldToPreparation(c *gin.Context) {
	var input domain.PhaseRevokeInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.ReturnFieldToPreparation(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": domain.ProjectStatusPreparing})
}

func (h *Handler) requestRollback(c *gin.Context) {
	var input domain.RollbackRequestInput
	if !decode(c, &input) {
		return
	}
	id, err := h.service.RequestRollback(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, map[string]string{"id": id, "status": "PENDING_APPROVAL"})
}
func (h *Handler) decideRollback(c *gin.Context) {
	var input domain.RollbackDecisionInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.DecideRollback(c.Request.Context(), principal(c), c.Param("id"), c.Param("request_id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": strings.ToUpper(strings.TrimSpace(input.Decision))})
}
func (h *Handler) withdrawRollback(c *gin.Context) {
	var input domain.RollbackWithdrawInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.WithdrawRollback(c.Request.Context(), principal(c), c.Param("id"), c.Param("request_id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "WITHDRAWN"})
}
func (h *Handler) requestReportCorrection(c *gin.Context) {
	var input domain.ReportCorrectionRequestInput
	if !decode(c, &input) {
		return
	}
	id, err := h.service.RequestReportCorrection(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, map[string]string{"id": id, "status": "PENDING_APPROVAL"})
}
func (h *Handler) decideReportCorrection(c *gin.Context) {
	var input domain.ReportCorrectionDecisionInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.DecideReportCorrection(c.Request.Context(), principal(c), c.Param("id"), c.Param("request_id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": strings.ToUpper(strings.TrimSpace(input.Decision))})
}
func (h *Handler) submitFieldRecord(c *gin.Context) {
	var input domain.FieldRecordInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.SubmitFieldRecord(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, map[string]string{"status": "RECORDED"})
}

func (h *Handler) checkInField(c *gin.Context) {
	var input domain.FieldCheckInInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.CheckInField(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, map[string]string{"status": "CHECKED_IN"})
}

func (h *Handler) captureFieldSignature(c *gin.Context) {
	var input domain.FieldSignatureInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.CaptureFieldSignature(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, map[string]string{"status": "SIGNED"})
}

func (h *Handler) startFieldExecution(c *gin.Context) {
	var input domain.FieldStartInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.StartFieldExecution(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "实施中"})
}
func (h *Handler) reportDeviation(c *gin.Context) {
	var input domain.DeviationInput
	if !decode(c, &input) {
		return
	}
	id, err := h.service.ReportDeviation(c.Request.Context(), principal(c), c.Param("id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, map[string]string{"id": id, "status": "PENDING"})
}

func (h *Handler) reviewDeviation(c *gin.Context) {
	var input domain.DeviationReviewInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.ReviewDeviation(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": strings.ToUpper(input.Decision)})
}

// syncPersonnelIdentities 回基础平台负责人目录复核人员资质档案，标记离职/查无此人。
func (h *Handler) syncPersonnelIdentities(c *gin.Context) {
	result, err := h.service.SyncPersonnelIdentities(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}

func (h *Handler) listCapabilities(c *gin.Context) {
	items, err := h.service.ListCapabilities(c.Request.Context(), principal(c), strings.ToUpper(c.Query("resource_type")))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

// capabilityUpsertRequest 在 HTTP 边界将可选日期保留为字符串。
// 直接绑定 time.Time 会在 PERSON 专用规范化有意丢弃这些
// 字段前，就拒绝旧客户端传入的空字符串。
type capabilityUpsertRequest struct {
	ResourceType string   `json:"resource_type"`
	ResourceID   string   `json:"resource_id"`
	ResourceName string   `json:"resource_name"`
	UserID       string   `json:"user_id"`
	Codes        []string `json:"codes"`
	ValidFrom    string   `json:"valid_from"`
	ValidUntil   string   `json:"valid_until"`
	Status       string   `json:"status"`
	UsageScope   string   `json:"usage_scope"`
}

func (input capabilityUpsertRequest) capability() (domain.Capability, error) {
	item := domain.Capability{
		ResourceType: input.ResourceType,
		ResourceID:   input.ResourceID,
		ResourceName: input.ResourceName,
		UserID:       input.UserID,
		Codes:        input.Codes,
		Status:       input.Status,
		UsageScope:   input.UsageScope,
	}
	// 人员资质不受日期限制，旧客户端即使仍携带空日期也应被正常接受并忽略。
	if strings.EqualFold(strings.TrimSpace(input.ResourceType), "EQUIPMENT") {
		var err error
		item.ValidFrom, err = parseFlexibleTime(input.ValidFrom)
		if err != nil {
			return item, application.ValidationError("检定开始时间格式不正确")
		}
		item.ValidUntil, err = parseFlexibleTime(input.ValidUntil)
		if err != nil {
			return item, application.ValidationError("检定到期时间格式不正确")
		}
	}
	return item, nil
}

func (h *Handler) upsertCapability(c *gin.Context) {
	var input capabilityUpsertRequest
	if !decode(c, &input) {
		return
	}
	capability, err := input.capability()
	if err != nil {
		writeServiceError(c, err)
		return
	}
	item, err := h.service.UpsertCapability(c.Request.Context(), principal(c), capability)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

// returnEquipment 归还某台设备：写回归还时间，释放占用并让设备回到「在公司」。
func (h *Handler) returnEquipment(c *gin.Context) {
	var input struct {
		ResourceID string `json:"resource_id"`
	}
	if !decode(c, &input) {
		return
	}
	if err := h.service.ReturnEquipment(c.Request.Context(), principal(c), c.Param("id"), input.ResourceID); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"resource_id": input.ResourceID, "status": "RETURNED"})
}

// listEquipmentReservations 返回设备占用情况，供实施准备选择器置灰已被其他服务项占用的设备。
func (h *Handler) listEquipmentReservations(c *gin.Context) {
	items, err := h.service.ListEquipmentReservations(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

func (h *Handler) listEquipment(c *gin.Context) {
	query, err := pageParams(c)
	if err != nil {
		writeError(c, http.StatusUnprocessableEntity, "PM_VALIDATION_ERROR", "分页参数不合法")
		return
	}
	items, err := h.service.ListEquipment(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	// 设备列表尚未下推分页，仍在内存中按既有切片语义分页：未显式传正数 page_size 时
	// pageSlice 原样返回全部行（与回退前一致）；all 快照模式与项目/服务项一致地只取
	// 前 maximumSnapshotRows 行，由 truncated 标出截断。
	items, total := pageSlice(items, query.Page, query.PageSize)
	writePage(c, items, total, query)
}
func (h *Handler) upsertEquipment(c *gin.Context) {
	var input domain.Capability
	if !decode(c, &input) {
		return
	}
	item, err := h.service.UpsertEquipment(c.Request.Context(), principal(c), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}
func (h *Handler) deleteEquipment(c *gin.Context) {
	if err := h.service.DeleteEquipment(c.Request.Context(), principal(c), c.Param("resource_id")); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"resource_id": c.Param("resource_id"), "status": "DELETED"})
}
func (h *Handler) listSites(c *gin.Context) {
	items, err := h.service.ListSites(c.Request.Context(), principal(c), c.Query("status"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}

func (h *Handler) upsertSite(c *gin.Context) {
	var input domain.Site
	if !decode(c, &input) {
		return
	}
	item, err := h.service.UpsertSite(c.Request.Context(), principal(c), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) deleteSite(c *gin.Context) {
	if err := h.service.DeleteSite(c.Request.Context(), principal(c), c.Param("site_code")); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": "DISABLED"})
}

func (h *Handler) listRules(c *gin.Context) {
	items, err := h.service.ListRules(c.Request.Context(), principal(c), c.Query("kind"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, items)
}
func (h *Handler) createRule(c *gin.Context) {
	var input domain.Rule
	if !decode(c, &input) {
		return
	}
	item, err := h.service.CreateRule(c.Request.Context(), principal(c), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, item)
}
func (h *Handler) updateRule(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		writeError(c, http.StatusBadRequest, "PM_INVALID_ID", "规则编号不合法")
		return
	}
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(c, &input) {
		return
	}
	if input.Enabled == nil {
		writeServiceError(c, application.ErrValidation)
		return
	}
	item, err := h.service.SetRuleEnabled(c.Request.Context(), principal(c), c.Query("kind"), id, *input.Enabled)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

// updateConfigRule 整行更新五套配置中的某一条（名称、启停开关与 kind 专属字段）。
func (h *Handler) updateConfigRule(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		writeError(c, http.StatusBadRequest, "PM_INVALID_ID", "规则编号不合法")
		return
	}
	var input domain.Rule
	if !decode(c, &input) {
		return
	}
	item, err := h.service.UpdateRule(c.Request.Context(), principal(c), id, input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

// deleteRule 删除一条配置规则。kind 从查询串取（与启停接口一致）：各类配置分别成表，
// 只有 kind 能确定目标表，缺少时应用层直接拒绝而不是猜一个默认类型。
func (h *Handler) deleteRule(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		writeError(c, http.StatusBadRequest, "PM_INVALID_ID", "规则编号不合法")
		return
	}
	removed, err := h.service.DeleteRule(c.Request.Context(), principal(c), c.Query("kind"), id)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, removed)
}

// getSplitPolicy / saveSplitPolicy 读写默认分组规则（原型 PG-CFG-01 第一块）。
func (h *Handler) getSplitPolicy(c *gin.Context) {
	policy, err := h.service.GetSplitPolicy(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, policy)
}

func (h *Handler) saveSplitPolicy(c *gin.Context) {
	var input domain.SplitPolicy
	if !decode(c, &input) {
		return
	}
	policy, err := h.service.SaveSplitPolicy(c.Request.Context(), principal(c), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, policy)
}

// listDetectionCategories / saveDetectionCategory / deleteDetectionCategory 分别处理检测类别的列表、保存和删除。
// 维护检测类别域（原型第二块）：默认体系要求、必备资质、是否特殊方法。
func (h *Handler) listDetectionCategories(c *gin.Context) {
	items, err := h.service.ListDetectionCategories(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// listContractDetectionCategories 仅向通过机器身份认证的合同系统提供当前启用项。
// 禁用项属于项目管理配置历史，不得继续出现在新合同的服务项选择中。
func (h *Handler) listContractDetectionCategories(c *gin.Context) {
	items, err := h.service.ListDetectionCategories(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	enabled := make([]domain.DetectionCategory, 0, len(items))
	for _, item := range items {
		if item.Enabled {
			enabled = append(enabled, item)
		}
	}
	writeData(c, http.StatusOK, map[string]any{"items": enabled, "total": len(enabled)})
}

func (h *Handler) saveDetectionCategory(c *gin.Context) {
	var input domain.DetectionCategory
	if !decode(c, &input) {
		return
	}
	item, err := h.service.SaveDetectionCategory(c.Request.Context(), principal(c), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

// importDetectionCategories 批量导入检测类别域（页面的「导入」入口）。
func (h *Handler) importDetectionCategories(c *gin.Context) {
	h.confirmDetectionCategoryImport(c)
}

func (h *Handler) deleteDetectionCategory(c *gin.Context) {
	// 路由参数可能带编码的类别名（含空格/中文），按原值解码后再交给应用层。
	category, err := url.PathUnescape(c.Param("category"))
	if err != nil {
		writeError(c, http.StatusBadRequest, "PM_INVALID_CATEGORY", "检测类别不合法")
		return
	}
	if err := h.service.DeleteDetectionCategory(c.Request.Context(), principal(c), category); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"category": category})
}

// listSplitOverrides / saveSplitOverride / deleteSplitOverride 维护覆盖规则（原型第三块）。
func (h *Handler) listSplitOverrides(c *gin.Context) {
	items, err := h.service.ListSplitOverrides(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (h *Handler) saveSplitOverride(c *gin.Context) {
	var input domain.SplitOverride
	if !decode(c, &input) {
		return
	}
	item, err := h.service.SaveSplitOverride(c.Request.Context(), principal(c), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, item)
}

func (h *Handler) deleteSplitOverride(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		writeError(c, http.StatusBadRequest, "PM_INVALID_ID", "覆盖规则编号不合法")
		return
	}
	removed, err := h.service.DeleteSplitOverride(c.Request.Context(), principal(c), id)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, removed)
}

// reviewSpecialMethod 技术总监对特殊方法服务项复核，通过后才能发布渗透测试专项计划。
func (h *Handler) reviewSpecialMethod(c *gin.Context) {
	var input domain.SpecialMethodReviewInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.ReviewSpecialMethod(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": strings.ToUpper(strings.TrimSpace(input.Decision))})
}

// updateReportStatus 推进服务项报告状态（编制中→已审核→已签发→已归档）。
func (h *Handler) updateReportStatus(c *gin.Context) {
	var input domain.ReportStatusInput
	if !decode(c, &input) {
		return
	}
	if err := h.service.UpdateReportStatus(c.Request.Context(), principal(c), c.Param("id"), input); err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, map[string]string{"status": strings.ToUpper(strings.TrimSpace(input.Phase))})
}

// maxJSONBodyBytes 是普通JSON写接口的请求体读取上限（2MiB）。
// 证据上传（uploadEvidence，21MiB）与合同导入等大载荷入口各自在本文件内直接
// 调用 http.MaxBytesReader 并跳过 decode，因此不经过本上限。
const maxJSONBodyBytes = 2 << 20

// decode 读取并校验单个JSON请求体，把读取范围限制在 maxJSONBodyBytes 之内。
// 参数：c 为请求上下文，target 为待绑定的输入结构。
// 返回值：绑定成功为真；超限返回413，其他格式错误保留原有400错误模型。
// 注意：本轮不启用 DisallowUnknownFields，避免破坏既有客户端的多余字段。
func decode(c *gin.Context, target any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxJSONBodyBytes)
	if err := c.ShouldBindJSON(target); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(c, http.StatusRequestEntityTooLarge, "PM_BODY_TOO_LARGE", "请求内容超出大小上限")
			return false
		}
		writeError(c, http.StatusBadRequest, "PM_INVALID_JSON", "请求内容不合法")
		return false
	}
	return true
}
func writeServiceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, application.ErrForbidden), errors.Is(err, platform.ErrDataScopeDenied):
		writeError(c, http.StatusForbidden, "PM_SCOPE_FORBIDDEN", "资源不在当前授权数据范围内")
	case errors.Is(err, application.ErrNotFound):
		writeError(c, http.StatusNotFound, "PM_NOT_FOUND", "资源不存在")
	case errors.Is(err, application.ErrPrecondition):
		// 请求合法但服务项尚未走到该步骤：409 + 具体缺哪一步，而不是让用户以为填错了表单。
		writeError(c, http.StatusConflict, "PM_PRECONDITION_FAILED", serviceMessage(err, "服务项当前状态不满足该操作的前置条件"))
	case errors.Is(err, application.ErrValidation):
		// 服务层可携带字段级原因（例如缺哪个合规要素），优先展示它。
		writeError(c, http.StatusUnprocessableEntity, "PM_VALIDATION_ERROR", serviceMessage(err, "请求参数不合法"))
	case errors.Is(err, application.ErrResourceConflict):
		// 设备等资源的占用冲突必须把占用方与日期返给用户，否则无法调整时段。
		writeError(c, http.StatusConflict, "PM_RESOURCE_CONFLICT", serviceMessage(err, "该资源在所选时段已被占用"))
	case errors.Is(err, application.ErrIdempotencyConflict):
		// 同一个 Idempotency-Key 被用于另一份导入内容：既不能覆盖首次结果，也不能重复写入。
		writeError(c, http.StatusConflict, "PM_IMPORT_IDEMPOTENCY_CONFLICT", serviceMessage(err, "该幂等键已用于另一份导入内容，请重新检测后再确认"))
	case errors.Is(err, application.ErrDuplicateProject):
		// 同一合同版本已有项目：这是业务可判断的重复操作，必须给出项目编号与替代动作，
		// 不能让它以 MySQL 1062 的形式兜底成 500「服务暂不可用」。
		writeError(c, http.StatusConflict, "PM_DUPLICATE_PROJECT", serviceMessage(err, "该合同已存在项目，不能重复创建"))
	case errors.Is(err, application.ErrConflict):
		writeError(c, http.StatusConflict, "PM_STATE_CONFLICT", "资源状态已被其他操作修改，请刷新后重试")
	case errors.Is(err, application.ErrServiceTimeout):
		writeError(c, http.StatusServiceUnavailable, "PM_SERVICE_TIMEOUT", "服务处理超时，请稍后重试")
	case errors.Is(err, application.ErrPersonnelUnavailable):
		writeError(c, http.StatusServiceUnavailable, "PM_PERSONNEL_UNAVAILABLE", "基础平台人员目录尚未配置或暂不可用")
	case errors.Is(err, application.ErrContractUnavailable):
		writeError(c, http.StatusServiceUnavailable, "PM_CONTRACT_UNAVAILABLE", "已审批合同服务暂不可用，请稍后重试")
	case errors.Is(err, application.ErrFieldEvidenceWindowExceeded):
		// 该服务项的事件已超过单次可核验上限：判定不可信，读写都拒绝。
		// 不能退化成"按部分事件下结论"，否则缺项判定又变回窗口近似。
		writeError(c, http.StatusInternalServerError, "PM_FIELD_EVIDENCE_WINDOW_EXCEEDED", "该服务项的现场证据事件超过单次可核验上限（1000 条），请归档历史事件后再确认完成")
	case errors.Is(err, application.ErrFieldEvidenceUnavailable):
		writeError(c, http.StatusServiceUnavailable, "PM_FIELD_EVIDENCE_UNAVAILABLE", "现场证据核验能力不可用，暂时无法判定缺项，请稍后重试")
	default:
		writeError(c, http.StatusInternalServerError, "PM_INTERNAL_ERROR", "服务暂不可用")
	}
}

// serviceMessage 优先使用服务层给出的用户可读原因，缺失时回落到固定的通用文案。
func serviceMessage(err error, fallback string) string {
	if reason := strings.TrimSpace(application.UserMessage(err)); reason != "" {
		return reason
	}
	return fallback
}
func writeData(c *gin.Context, status int, data any) { c.JSON(status, gin.H{"data": data}) }
func writeError(c *gin.Context, status int, code, message string) {
	c.JSON(status, gin.H{"code": code, "message": message})
}
