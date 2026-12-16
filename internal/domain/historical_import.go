package domain

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// 历史项目导入档位。校验强度随「接管深度」递增：
//   - ARCHIVED：已完结，只落终态，不产生业务事件；
//   - TERMINATED：已终止，全部服务项终止；
//   - TAKEOVER：进行中，导入后要在系统里继续分配、准备、现场与报告；
//   - DISPLAY_ONLY：数据不完备，只登记主档，不进统计与任务流。
const (
	HistoricalModeArchived    = "ARCHIVED"
	HistoricalModeTerminated  = "TERMINATED"
	HistoricalModeTakeover    = "TAKEOVER"
	HistoricalModeDisplayOnly = "DISPLAY_ONLY"
)

// 历史项目导入的规模上限：与既有导入保持同一量级的可控批次。
const (
	MaxHistoricalProjects         = 500
	MaxHistoricalServiceItems     = 200
	MaxHistoricalEngineersPerItem = 50
)

// historicalServiceStatuses 是允许导入的服务项状态全集。
// 不在表内的旧系统自定义状态一律拒绝，不做静默降级：
// 未知状态会被项目状态派生按等级 0 处理，把项目拖回「待拆解确认」。
var historicalServiceStatuses = map[string]struct{}{
	ServiceItemStatusPendingConfirm: {},
	"待复核":                           {},
	ProjectStatusPendingAllocation:  {},
	ProjectStatusPendingExecution:   {},
	ProjectStatusPreparing:          {},
	ProjectStatusInProgress:         {},
	ProjectStatusException:          {},
	ProjectStatusFieldCompleted:     {},
	ProjectStatusTerminated:         {},
}

// historicalReportPhases 是允许导入的报告阶段。
var historicalReportPhases = map[string]struct{}{
	ReportPhaseNone:       {},
	ReportPhaseRectifying: {},
	ReportPhaseCompiling:  {},
	ReportPhaseReviewed:   {},
	ReportPhaseIssued:     {},
	ReportPhaseArchived:   {},
}

// historicalProjectStatuses 是 DISPLAY_ONLY 档位允许声明的项目状态。
var historicalProjectStatuses = func() map[string]struct{} {
	out := map[string]struct{}{}
	for _, status := range projectStatusNodes {
		out[status] = struct{}{}
	}
	for _, status := range []string{ProjectStatusTerminated, ProjectStatusSupplementRequired} {
		out[status] = struct{}{}
	}
	return out
}()

var historicalSourceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)
var historicalIdentityPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// 各档位允许的服务项状态集合。
var historicalModeStatuses = map[string]map[string]struct{}{
	HistoricalModeArchived:   {ProjectStatusFieldCompleted: {}},
	HistoricalModeTerminated: {ProjectStatusTerminated: {}},
	HistoricalModeTakeover: {
		ProjectStatusPendingAllocation: {},
		ProjectStatusPendingExecution:  {},
		ProjectStatusPreparing:         {},
		ProjectStatusInProgress:        {},
		ProjectStatusException:         {},
	},
}

// HistoricalServiceItemInput 是一行历史服务项导入输入。
type HistoricalServiceItemInput struct {
	Seq              int
	Category         string
	Site             string
	SiteCode         string
	Batch            string
	Requirement      string
	System           string
	SystemLevel      string
	SystemStandard   string
	TestMode         string
	Status           string
	ReportStatus     string
	PlannedStart     string
	PlannedEnd       string
	TeamLeadID       string
	ProjectManagerID string
	EngineerIDs      []string
	RequiredCodes    []string
}

// HistoricalProjectInput 是一个历史项目的导入输入。
type HistoricalProjectInput struct {
	SourceID          string
	Name              string
	Customer          string
	CustomerID        string
	ManagerIdentityID string
	OwnerOrgID        string
	Due               string
	Team              string
	Category          string
	Contract          string
	Mode              string
	DeclaredStatus    string
	Items             []HistoricalServiceItemInput
}

// HistoricalProjectPlan 是通过校验、可直接落库的历史项目计划。
type HistoricalProjectPlan struct {
	Project        Project
	Items          []ServiceItem
	Mode           string
	DeclaredStatus string
	DerivedStatus  string
	ReportStage    string
	Progress       int
	Warnings       []string
}

// IsHistoricalMode 判断档位是否合法。
// 参数：mode 为待判断档位。
// 返回值：合法返回 true。
func IsHistoricalMode(mode string) bool {
	switch mode {
	case HistoricalModeArchived, HistoricalModeTerminated, HistoricalModeTakeover, HistoricalModeDisplayOnly:
		return true
	default:
		return false
	}
}

// NormalizeHistoricalMode 把导入方式列的中文写法或英文代码归一为内部档位代码。
// 参数：raw 为用户填写的导入方式（已完结/进行中/接管/进行中接管/已终止/仅展示或英文代码）。
// 返回值：内部档位代码；无法识别的值原样（去空白、大写）返回，交由校验拒绝。
func NormalizeHistoricalMode(raw string) string {
	value := strings.TrimSpace(raw)
	switch value {
	case "已完结":
		return HistoricalModeArchived
	case "进行中", "接管", "进行中接管":
		return HistoricalModeTakeover
	case "已终止":
		return HistoricalModeTerminated
	case "仅展示":
		return HistoricalModeDisplayOnly
	}
	return strings.ToUpper(value)
}

// HistoricalTakeoverStatuses 返回 TAKEOVER 允许的派生项目状态（只读副本）。
// 参数：无。
// 返回值：状态切片。
func HistoricalTakeoverStatuses() []string {
	return []string{
		ProjectStatusPendingAllocation, ProjectStatusPendingExecution,
		ProjectStatusPreparing, ProjectStatusInProgress, ProjectStatusException,
	}
}

// ValidateHistoricalProjectInput 校验一个历史项目输入并生成落库计划。
// 参数：input 为导入行；categoryEnabled 判断检测类别是否启用；today 为业务日。
// 返回值：通过校验的计划、校验问题、非阻断警告；任一问题即不允许落库，
// 警告只用于预览提示（例如导入后会立即超期），不得当作失败原因。
func ValidateHistoricalProjectInput(input HistoricalProjectInput, categoryEnabled func(string) bool, today time.Time) (HistoricalProjectPlan, []string, []string) {
	plan := HistoricalProjectPlan{Mode: NormalizeHistoricalMode(input.Mode), DeclaredStatus: strings.TrimSpace(input.DeclaredStatus)}
	issues := make([]string, 0, 4)
	fail := func(format string, args ...any) { issues = append(issues, fmt.Sprintf(format, args...)) }

	if !IsHistoricalMode(plan.Mode) {
		fail("导入档位只能是 ARCHIVED / TERMINATED / TAKEOVER / DISPLAY_ONLY")
	}
	sourceID := strings.TrimSpace(input.SourceID)
	if !historicalSourceIDPattern.MatchString(sourceID) {
		fail("历史项目编号为空或含非法字符（仅字母、数字、点、下划线、冒号、连字符，最长 64）")
	}
	name, customer := strings.TrimSpace(input.Name), strings.TrimSpace(input.Customer)
	if name == "" || len([]rune(name)) > 255 {
		fail("项目名称必填且不超过 255 个字符")
	}
	if customer == "" || len([]rune(customer)) > 255 {
		fail("委托单位必填且不超过 255 个字符")
	}
	if ownerOrg := strings.TrimSpace(input.OwnerOrgID); ownerOrg == "" || len(ownerOrg) > 64 {
		fail("所属组织编号必填且不超过 64 个字符")
	}
	if due := strings.TrimSpace(input.Due); len([]rune(due)) > 64 {
		fail("项目期限不超过 64 个字符")
	}
	if team := strings.TrimSpace(input.Team); len([]rune(team)) > 128 {
		fail("团队名称不超过 128 个字符")
	}
	if contract := strings.TrimSpace(input.Contract); len(contract) > 64 {
		fail("原合同编号不超过 64 个字符")
	}
	customerID := strings.TrimSpace(input.CustomerID)
	if customerID != "" && !isDecimalDigits(customerID) {
		// 方案口径：非数字客户主键允许导入但给警告——只是无法关联 CRM 客户历史。
		plan.Warnings = append(plan.Warnings, "客户主键不是合同/CRM 的数字主键，无法关联 CRM 客户历史（仅按名称展示）")
	}
	if len(customerID) > 64 {
		fail("客户主键不超过 64 个字符")
	}
	if declared := strings.TrimSpace(input.DeclaredStatus); declared != "" {
		if len([]rune(declared)) > 32 {
			fail("声明的项目状态不超过 32 个字符")
		} else if _, ok := historicalProjectStatuses[declared]; !ok {
			fail("声明的项目状态不合法：%s", declared)
		}
	}
	managerID := strings.TrimSpace(input.ManagerIdentityID)
	if managerID != "" && !historicalIdentityPattern.MatchString(managerID) {
		fail("项目经理标识含非法字符")
	}
	itemCount := len(input.Items)
	switch plan.Mode {
	case HistoricalModeDisplayOnly:
		if itemCount > MaxHistoricalServiceItems {
			fail("每个项目最多 %d 个服务项", MaxHistoricalServiceItems)
		}
		if itemCount == 0 {
			// 无服务项时项目状态回退到声明值，必须显式给出且合法。
			if plan.DeclaredStatus == "" {
				fail("仅展示档位在没有服务项时必须声明项目状态（declared_status）")
			} else if _, ok := historicalProjectStatuses[plan.DeclaredStatus]; !ok {
				fail("声明的项目状态不合法：%s", plan.DeclaredStatus)
			}
		}
	default:
		if itemCount == 0 || itemCount > MaxHistoricalServiceItems {
			fail("每个项目需包含 1 至 %d 个服务项", MaxHistoricalServiceItems)
		}
		if managerID == "" {
			// 所有需要进入任务流的档位都要求负责人身份，否则责任归属与审批链无法解析。
			if plan.Mode == HistoricalModeTakeover {
				fail("进行中接管项目必须提供项目经理的平台身份标识")
			}
		}
	}

	items := make([]ServiceItem, 0, itemCount)
	statusProjection := make([]ProjectStatusItem, 0, itemCount)
	seenSeq := make(map[int]struct{}, itemCount)
	for index, raw := range input.Items {
		rowNo := index + 1
		item, itemIssues, warnings := validateHistoricalServiceItem(raw, plan.Mode, categoryEnabled, today)
		if len(itemIssues) > 0 {
			for _, issue := range itemIssues {
				fail("第 %d 个服务项：%s", rowNo, issue)
			}
			continue
		}
		if raw.Seq > 0 {
			if _, dup := seenSeq[raw.Seq]; dup {
				fail("第 %d 个服务项：行序号 %d 重复", rowNo, raw.Seq)
				continue
			}
			seenSeq[raw.Seq] = struct{}{}
		}
		plan.Warnings = append(plan.Warnings, warnings...)
		items = append(items, item)
		statusProjection = append(statusProjection, ProjectStatusItem{Status: item.Status, ReportStatus: item.ReportStatus})
	}
	if len(issues) > 0 {
		return HistoricalProjectPlan{}, issues, plan.Warnings
	}
	if plan.Mode == HistoricalModeDisplayOnly && len(items) == 0 {
		plan.DerivedStatus = plan.DeclaredStatus
	} else {
		plan.DerivedStatus = DeriveProjectStatus(statusProjection, "NONE", plan.DeclaredStatus)
		plan.ReportStage = DeriveProjectReportStage(statusProjection)
		plan.Progress = DeriveProjectProgress(statusProjection)
		if problem := historicalDerivedStatusProblem(plan.Mode, plan.DerivedStatus); problem != "" {
			issues = append(issues, problem)
			return HistoricalProjectPlan{}, issues, plan.Warnings
		}
	}
	project := Project{
		SourceKind: "HISTORICAL", SourceID: sourceID, ScopeVersion: 0,
		Name: name, Customer: customer, CustomerID: customerID,
		Contract: strings.TrimSpace(input.Contract), ContractVersion: "",
		OwnerOrgID: strings.TrimSpace(input.OwnerOrgID), ManagerIdentityID: managerID,
		Manager: strings.TrimSpace(input.ManagerIdentityID), Team: strings.TrimSpace(input.Team),
		Category: strings.TrimSpace(input.Category), Due: strings.TrimSpace(input.Due),
		Status: plan.DerivedStatus, Progress: plan.Progress, SupplementStatus: "NONE", Services: len(items), Version: 1,
	}
	plan.Project = project
	plan.Items = items
	return plan, nil, plan.Warnings
}

// historicalDerivedStatusProblem 校验系统派生状态是否落在该档位允许的集合内。
// 参数：mode 为档位，derived 为派生项目状态。
// 返回值：违规说明；合法返回空串。
func historicalDerivedStatusProblem(mode, derived string) string {
	switch mode {
	case HistoricalModeArchived:
		if derived != ProjectStatusCompleted {
			return "已完结档位的服务项必须全部为「现场实施完成」且报告已归档，当前派生为「" + derived + "」"
		}
	case HistoricalModeTerminated:
		if derived != ProjectStatusTerminated {
			return "已终止档位的服务项必须全部为「已终止」，当前派生为「" + derived + "」"
		}
	case HistoricalModeTakeover:
		for _, allowed := range HistoricalTakeoverStatuses() {
			if derived == allowed {
				return ""
			}
		}
		return "进行中档位的服务项必须落在「待分配」到「异常处理中」之间，当前派生为「" + derived + "」"
	}
	return ""
}

// validateHistoricalServiceItem 校验一行服务项。
// 参数：raw 为输入行，mode 为档位，categoryEnabled 判断类别启用，today 为业务日。
// 返回值：服务项、校验问题、警告。
func validateHistoricalServiceItem(raw HistoricalServiceItemInput, mode string, categoryEnabled func(string) bool, today time.Time) (ServiceItem, []string, []string) {
	issues := make([]string, 0, 4)
	warnings := make([]string, 0, 2)
	fail := func(format string, args ...any) { issues = append(issues, fmt.Sprintf(format, args...)) }

	status := strings.TrimSpace(raw.Status)
	if _, ok := historicalServiceStatuses[status]; !ok {
		fail("服务项状态「%s」不在允许集合内，请在预览阶段映射到系统状态", status)
	}
	if allowed, ok := historicalModeStatuses[mode]; ok {
		if _, ok := allowed[status]; !ok {
			fail("档位 %s 不接受服务项状态「%s」", mode, status)
		}
	}
	reportStatus := strings.ToUpper(strings.TrimSpace(raw.ReportStatus))
	if status == ProjectStatusFieldCompleted {
		if reportStatus == "" {
			fail("现场实施完成的服务项必须提供报告状态")
		} else if _, ok := historicalReportPhases[reportStatus]; !ok {
			fail("报告阶段「%s」不合法", reportStatus)
		}
	} else if reportStatus != "" {
		fail("只有现场实施完成的服务项可以携带报告状态")
	}
	category := strings.TrimSpace(raw.Category)
	if category == "" {
		fail("检测类别必填")
	} else if categoryEnabled != nil && !categoryEnabled(category) {
		fail("检测类别「%s」未启用，请先在检测类别字典中启用", category)
	}
	site := strings.TrimSpace(raw.Site)
	if site == "" {
		fail("实施场所必填")
	}
	// 长度必须与持久列对齐：否则预检 READY 的 CSV 在提交时才因 MySQL 1406/截断失败。
	for _, field := range []struct {
		value string
		max   int
		label string
	}{
		{site, 255, "实施场所"},
		{strings.TrimSpace(raw.SiteCode), 64, "场所编码"},
		{strings.TrimSpace(raw.Batch), 64, "批次"},
		{strings.TrimSpace(raw.System), 128, "系统"},
		{strings.TrimSpace(raw.SystemLevel), 64, "系统等级"},
		{strings.TrimSpace(raw.SystemStandard), 128, "体系标准"},
		{category, 255, "检测类别"},
		{strings.TrimSpace(raw.PlannedStart), 32, "计划开始"},
		{strings.TrimSpace(raw.PlannedEnd), 32, "计划结束"},
	} {
		if len([]rune(field.value)) > field.max {
			fail("%s 不超过 %d 个字符", field.label, field.max)
		}
	}
	modeValue := strings.ToUpper(firstNonEmptyDomain(strings.TrimSpace(raw.TestMode), "STANDARD"))
	if modeValue != "STANDARD" && modeValue != "PENETRATION" {
		fail("检测方法只能是 STANDARD 或 PENETRATION")
	}

	plannedStart, plannedEnd := strings.TrimSpace(raw.PlannedStart), strings.TrimSpace(raw.PlannedEnd)
	if mode == HistoricalModeTakeover {
		if plannedStart == "" || plannedEnd == "" {
			fail("进行中接管项目必须提供计划开始与计划结束日期")
		}
		if strings.TrimSpace(raw.TeamLeadID) == "" || strings.TrimSpace(raw.ProjectManagerID) == "" {
			fail("进行中接管项目必须提供服务项团队负责人与项目经理")
		}
		if len(raw.EngineerIDs) == 0 {
			fail("进行中接管项目必须至少提供一名实施工程师")
		}
	}
	if len(raw.EngineerIDs) > MaxHistoricalEngineersPerItem {
		fail("单个服务项最多 %d 名工程师", MaxHistoricalEngineersPerItem)
	}
	for _, id := range append([]string{raw.TeamLeadID, raw.ProjectManagerID}, raw.EngineerIDs...) {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" && !historicalIdentityPattern.MatchString(trimmed) {
			fail("人员标识「%s」含非法字符", trimmed)
		}
		// pm_service_item 的人员列是 VARCHAR(64)，领域模式允许 128 个字符，
		// 这里必须按列宽收口，避免预检通过而提交 500。
		if len(trimmed) > 64 {
			fail("人员标识「%s」超过 64 个字符", trimmed)
		}
	}
	if plannedStart != "" || plannedEnd != "" {
		start, startErr := parseBusinessDate(plannedStart)
		end, endErr := parseBusinessDate(plannedEnd)
		if startErr != nil || endErr != nil {
			fail("计划开始与计划结束必须是 YYYY-MM-DD")
		} else if end.Before(start) {
			fail("计划结束必须不早于计划开始")
		} else if mode == HistoricalModeTakeover && end.Before(today) {
			warnings = append(warnings, "计划结束早于今天，导入后会立即进入 SLA 超期")
		}
	}

	if len(issues) > 0 {
		return ServiceItem{}, issues, warnings
	}
	engineers := make([]string, 0, len(raw.EngineerIDs))
	seen := make(map[string]struct{}, len(raw.EngineerIDs))
	for _, id := range raw.EngineerIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		engineers = append(engineers, trimmed)
	}
	item := ServiceItem{
		SourceServiceID:  fmt.Sprintf("HIST-%03d", raw.Seq),
		Batch:            firstNonEmptyDomain(strings.TrimSpace(raw.Batch), "第一批"),
		Site:             site,
		SiteCode:         strings.TrimSpace(raw.SiteCode),
		Category:         category,
		Requirement:      strings.TrimSpace(raw.Requirement),
		System:           strings.TrimSpace(raw.System),
		SystemLevel:      strings.TrimSpace(raw.SystemLevel),
		SystemStandard:   strings.TrimSpace(raw.SystemStandard),
		TestMode:         modeValue,
		Special:          yesNoDomain(modeValue == "PENETRATION"),
		Status:           status,
		ReportStatus:     reportStatus,
		PlannedStart:     plannedStart,
		PlannedEnd:       plannedEnd,
		TeamLeadID:       strings.TrimSpace(raw.TeamLeadID),
		ProjectManagerID: strings.TrimSpace(raw.ProjectManagerID),
		EngineerIDs:      engineers,
		RequiredCodes:    normalizeHistoricalCodes(raw.RequiredCodes),
		ConflictStatus:   "UNCHECKED",
		Version:          1,
	}
	return item, nil, warnings
}

// parseBusinessDate 解析业务日期（仅日期部分）。
// 参数：value 为 YYYY-MM-DD 文本。
// 返回值：当日零点时间与解析错误。
func parseBusinessDate(value string) (time.Time, error) {
	return time.Parse("2006-01-02", strings.TrimSpace(value))
}

func normalizeHistoricalCodes(codes []string) []string {
	out := make([]string, 0, len(codes))
	seen := make(map[string]struct{}, len(codes))
	for _, code := range codes {
		trimmed := strings.TrimSpace(code)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func isDecimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func firstNonEmptyDomain(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func yesNoDomain(ok bool) string {
	if ok {
		return "是"
	}
	return "否"
}

// ValidHistoricalSourceID 判断外部历史项目编号是否满足字符集与长度约束。
// 参数：value 为外部编号。
// 返回值：与导入校验共用同一正则判定。
func ValidHistoricalSourceID(value string) bool {
	return historicalSourceIDPattern.MatchString(value)
}

// ValidHistoricalIdentity 判断一个值是否已是符合人员标识正则的内部身份标识。
// 参数：value 为去空白后的输入值。
// 返回值：符合时按用户编号原样使用，不再当作姓名查询人员目录。
func ValidHistoricalIdentity(value string) bool {
	return historicalIdentityPattern.MatchString(value)
}
