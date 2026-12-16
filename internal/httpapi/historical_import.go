package httpapi

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/j-s-te/project-management/internal/application"
	"github.com/j-s-te/project-management/internal/domain"
)

// maximumHistoricalImportBytes 限制单个 CSV 的上传体积。
const maximumHistoricalImportBytes = 2 << 20

// maximumHistoricalImportRequestBytes 限制整个 multipart 请求体上限（两张 CSV + 表单开销），
// 在 FormFile/ParseMultipartForm 之前生效，避免超大请求先落盘/进内存再被拒绝。
const maximumHistoricalImportRequestBytes = 2*maximumHistoricalImportBytes + 1<<20

// historicalProjectHeaders 是 projects.csv 的最新中文表头（顺序即模板列顺序）。
// 面向业务人员：人员/组织可填姓名/名称，导入方式可填中文；列顺序与原英文模板一致。
var historicalProjectHeaders = []string{
	"历史项目编号", "项目名称", "委托单位", "项目经理", "负责组织",
	"项目期限", "团队", "检测类别", "原合同编号", "导入方式", "声明状态",
}

// historicalServiceItemHeaders 是 service_items.csv 的最新中文表头。
var historicalServiceItemHeaders = []string{
	"历史项目编号", "序号", "检测类别", "实施场所", "场所编码", "批次", "要求", "系统",
	"系统等级", "体系标准", "检测方法", "服务项状态", "报告阶段",
	"计划开始", "计划结束", "团队负责人", "项目经理", "工程师", "必检能力码",
}

// historicalProjectPreviousHeaders / historicalServiceItemPreviousHeaders 是上一版中文表头：
// 兼容此前已按旧中文模板填写/保存的文件，列顺序与最新表头一致。
var historicalProjectPreviousHeaders = []string{
	"历史项目编号", "项目名称", "委托单位", "客户编号", "项目经理身份标识", "负责组织编号",
	"项目期限", "团队", "检测类别", "原合同编号", "导入档位", "声明状态",
}

var historicalServiceItemPreviousHeaders = []string{
	"历史项目编号", "序号", "检测类别", "实施场所", "场所编码", "批次", "要求", "系统",
	"系统等级", "体系标准", "检测方法", "服务项状态", "报告阶段",
	"计划开始", "计划结束", "团队负责人标识", "项目经理标识", "工程师标识", "必检能力码",
}

// historicalProjectLegacyHeaders / historicalServiceItemLegacyHeaders 是旧英文表头：
// 兼容此前已按旧模板填写/保存的文件，列顺序与新表头一致。
var historicalProjectLegacyHeaders = []string{
	"source_id", "name", "customer", "customer_id", "manager_identity_id", "owner_org_id",
	"due", "team", "category", "contract", "mode", "declared_status",
}

var historicalServiceItemLegacyHeaders = []string{
	"source_id", "seq", "category", "site", "site_code", "batch", "requirement", "system",
	"system_level", "system_standard", "test_mode", "status", "report_status",
	"planned_start", "planned_end", "team_lead_id", "project_manager_id", "engineer_ids", "required_codes",
}

// historicalProjectHeaderVariants / historicalServiceItemHeaderVariants 是可接受表头集合：
// 最新中文为模板默认，上一版中文与最初英文保留向后兼容。
var historicalProjectHeaderVariants = [][]string{
	historicalProjectHeaders, historicalProjectPreviousHeaders, historicalProjectLegacyHeaders,
}
var historicalServiceItemHeaderVariants = [][]string{
	historicalServiceItemHeaders, historicalServiceItemPreviousHeaders, historicalServiceItemLegacyHeaders,
}

// historicalProjectExampleRow / historicalServiceItemExampleRow 是模板示例行：
// 使用中文导入方式、人员姓名与组织名称，内部编号一律使用明显的示例占位值，不编造真实 ID。
// 示例中存在可被人员/组织目录识别为姓名的占位填写（张三、李四、王五、示例测评中心），
// 仅用于展示新写法，用户应替换为本租户真实存在的姓名/组织名称后导入。
var historicalProjectExampleRow = []string{
	"HIST-DEMO-001", "示例等保测评项目", "示例委托单位", "张三", "示例测评中心",
	"2026-12-31", "示例团队", "等保测评", "HT-DEMO-001", "已完结", "",
}

var historicalServiceItemExampleRow = []string{
	"HIST-DEMO-001", "1", "等保测评", "示例实施场所", "SITE-DEMO-001", "第一批", "示例要求", "示例系统",
	"三级", "等保2.0", "STANDARD", "现场实施完成", "ARCHIVED",
	"2026-01-01", "2026-06-30", "李四", "张三", "王五", "CODE-DEMO-001",
}

// historicalImportTemplate 返回两张导入模板的 CSV 文本（纯表头）与示例 CSV，供前端展示/下载。
// 参数：c 为具备 project.history.import 的请求。
// 返回值：无；输出 {projects_csv, service_items_csv, projects_example_csv, service_items_example_csv}。
func (h *Handler) historicalImportTemplate(c *gin.Context) {
	writeData(c, http.StatusOK, historicalImportTemplateData())
}

// historicalImportTemplateData 组装模板响应 data：纯表头模板与含一行示例的示例 CSV 并存。
// 参数：无。
// 返回值：响应 data 映射。
func historicalImportTemplateData() gin.H {
	return gin.H{
		"projects_csv":              strings.Join(historicalProjectHeaders, ",") + "\n",
		"service_items_csv":         strings.Join(historicalServiceItemHeaders, ",") + "\n",
		"projects_example_csv":      historicalExampleCSV(historicalProjectHeaders, historicalProjectExampleRow),
		"service_items_example_csv": historicalExampleCSV(historicalServiceItemHeaders, historicalServiceItemExampleRow),
	}
}

// historicalExampleCSV 把表头与一行示例编码为 CSV（按需加引号并保留换行）。
// 参数：headers 为表头，row 为一行示例数据。
// 返回值：CSV 文本。
func historicalExampleCSV(headers, row []string) string {
	var builder strings.Builder
	writer := csv.NewWriter(&builder)
	_ = writer.Write(headers)
	_ = writer.Write(row)
	writer.Flush()
	return builder.String()
}

// previewHistoricalImport 只读预检整批历史项目，不写库。
// 参数：c 为 multipart 请求（projects/service_items 两个 CSV 文件）。
// 返回值：无；逐项目结论与统计。
func (h *Handler) previewHistoricalImport(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maximumHistoricalImportRequestBytes)
	inputs, _, err := h.readHistoricalImport(c)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	preview, err := h.service.PreviewHistoricalImport(c.Request.Context(), principal(c), inputs)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, preview)
}

// importHistoricalProjects 确认导入整批历史项目。
// 参数：c 为 multipart 请求，必须携带 Idempotency-Key。
// 返回值：无；导入结果或明确业务错误。
func (h *Handler) importHistoricalProjects(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maximumHistoricalImportRequestBytes)
	inputs, contentHash, err := h.readHistoricalImport(c)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	result, err := h.service.ImportHistoricalImport(c.Request.Context(), principal(c), c.GetHeader("Idempotency-Key"), contentHash, inputs)
	if err != nil {
		if _, keyErr := application.NormalizeImportIdempotencyKey(c.GetHeader("Idempotency-Key")); keyErr != nil {
			writeImportIdempotencyKeyError(c, keyErr)
			return
		}
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}

// listHistoricalImportBatches 返回当前租户的历史导入批次（分页）。
// 参数：c 为已鉴权请求，page 为页码（默认 1），page_size 为每页条数（默认 20，最大 100）。
// 返回值：无；批次摘要分页结果。
func (h *Handler) listHistoricalImportBatches(c *gin.Context) {
	page, _ := strconv.Atoi(strings.TrimSpace(c.Query("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(c.Query("page_size")))
	result, err := h.service.ListHistoricalImportBatches(c.Request.Context(), principal(c), page, pageSize)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}

// getHistoricalImportBatch 返回单个导入批次详情。
// 参数：c 为已鉴权请求，路径参数 id 为批次号。
// 返回值：无；批次与项目映射。
func (h *Handler) getHistoricalImportBatch(c *gin.Context) {
	detail, err := h.service.GetHistoricalImportBatch(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, detail)
}

// readHistoricalImport 读取两张 CSV 并组装整批导入输入。
// 参数：c 为 multipart 请求，字段 projects 与 service_items 均为 CSV。
// 返回值：导入输入、内容指纹、校验错误。
func (h *Handler) readHistoricalImport(c *gin.Context) ([]domain.HistoricalProjectInput, string, error) {
	projectsContent, err := readImportCSVFile(c, "projects")
	if err != nil {
		return nil, "", err
	}
	itemsContent, err := readImportCSVFile(c, "service_items")
	if err != nil {
		return nil, "", err
	}
	combined := make([]byte, 0, len(projectsContent)+len(itemsContent)+1)
	combined = append(combined, projectsContent...)
	combined = append(combined, 0)
	combined = append(combined, itemsContent...)
	contentHash := application.ImportContentHash(combined)

	projectRecords, projectHeader, err := parseImportCSV(projectsContent, historicalProjectHeaderVariants, domain.MaxHistoricalProjects)
	if err != nil {
		return nil, "", err
	}
	itemRecords, _, err := parseImportCSV(itemsContent, historicalServiceItemHeaderVariants, application.MaxHistoricalItemsPerBatch)
	if err != nil {
		return nil, "", err
	}
	projectColumns := historicalProjectColumnIndex(projectHeader)
	itemsByProject, err := historicalItemsByProject(itemRecords)
	if err != nil {
		return nil, "", err
	}
	inputs := make([]domain.HistoricalProjectInput, 0, len(projectRecords))
	seen := make(map[string]struct{}, len(projectRecords))
	for index, record := range projectRecords {
		// 按表头列名取值：新版模板去掉了「客户编号」列（客户名称填「委托单位」），
		// 旧版模板（含客户编号）仍按各自列位置兼容。
		value := func(key string) string {
			column, ok := projectColumns[key]
			if !ok {
				return ""
			}
			return cell(record, column)
		}
		input := domain.HistoricalProjectInput{
			SourceID:          value("source_id"),
			Name:              value("name"),
			Customer:          value("customer"),
			CustomerID:        value("customer_id"),
			ManagerIdentityID: value("manager_identity_id"),
			OwnerOrgID:        value("owner_org_id"),
			Due:               value("due"),
			Team:              value("team"),
			Category:          value("category"),
			Contract:          value("contract"),
			Mode:              value("mode"),
			DeclaredStatus:    value("declared_status"),
		}
		key := strings.TrimSpace(input.SourceID)
		if key != "" {
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				input.Items = itemsByProject[key]
			}
		}
		_ = index
		inputs = append(inputs, input)
	}
	return inputs, contentHash, nil
}

// readImportCSVFile 读取并校验单个 CSV 上传文件。
// 参数：c 为 multipart 请求，field 为文件字段名。
// 返回值：UTF-8 内容与校验错误。
func readImportCSVFile(c *gin.Context, field string) ([]byte, error) {
	file, err := c.FormFile(field)
	if err != nil || file.Size > maximumHistoricalImportBytes || !strings.EqualFold(filepath.Ext(file.Filename), ".csv") {
		return nil, application.ValidationError("请上传 projects.csv 与 service_items.csv，单个文件不超过 2MB")
	}
	opened, err := file.Open()
	if err != nil {
		return nil, application.ErrValidation
	}
	defer opened.Close()
	content, err := io.ReadAll(io.LimitReader(opened, maximumHistoricalImportBytes+1))
	if err != nil || len(content) == 0 || len(content) > maximumHistoricalImportBytes || !utf8.Valid(content) {
		return nil, application.ValidationError("文件为空、超过 2MB 或不是 UTF-8 编码")
	}
	return content, nil
}

// parseImportCSV 解析 CSV 并校验表头、单元格长度与数据行数上限。
// 参数：content 为文件内容，headers 为可接受的表头集合（任一完全匹配即可），maxDataRows 为数据行数上限。
// 返回值：除表头外的数据行；超限在读取阶段立即返回 422，不先构造整批结构。
func parseImportCSV(content []byte, headers [][]string, maxDataRows int) ([][]string, []string, error) {
	reader := csv.NewReader(bytes.NewReader(content))
	reader.FieldsPerRecord = -1
	records := make([][]string, 0, 64)
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, application.ValidationError("CSV 格式错误，请使用下载的模板")
		}
		for _, value := range row {
			if len(value) > 2000 {
				return nil, nil, application.ValidationError("单元格内容过长")
			}
		}
		records = append(records, row)
		if maxDataRows > 0 && len(records)-1 > maxDataRows {
			return nil, nil, application.ValidationError(fmt.Sprintf("数据行数超过上限（最多 %d 行）", maxDataRows))
		}
	}
	if len(records) == 0 {
		return nil, nil, application.ValidationError("CSV 为空，请使用下载的模板")
	}
	header := records[0]
	header[0] = strings.TrimPrefix(strings.TrimSpace(header[0]), "\ufeff")
	if len(headers) == 0 {
		return nil, nil, application.ValidationError("CSV 表头未配置")
	}
	if len(header) < len(headers[0]) {
		return nil, nil, application.ValidationError("CSV 表头列数不足，请使用下载的模板")
	}
	var matchedHeader []string
	for _, candidate := range headers {
		if len(header) < len(candidate) {
			continue
		}
		ok := true
		for index, expected := range candidate {
			if strings.TrimSpace(header[index]) != expected {
				ok = false
				break
			}
		}
		if ok {
			matchedHeader = candidate
			break
		}
	}
	if matchedHeader == nil {
		return nil, nil, application.ValidationError("CSV 表头不匹配，请使用下载的模板（最新中文表头、上一版中文表头或旧英文表头均可）")
	}
	return records[1:], matchedHeader, nil
}

// historicalItemsByProject 按项目编号分组服务项行。
// 参数：records 为 service_items.csv 数据行。
// 返回值：编号到服务项的映射；空编号行被忽略。
func historicalItemsByProject(records [][]string) (map[string][]domain.HistoricalServiceItemInput, error) {
	out := make(map[string][]domain.HistoricalServiceItemInput, len(records))
	for _, record := range records {
		sourceID := strings.TrimSpace(cell(record, 0))
		if sourceID == "" {
			continue
		}
		seq, _ := strconv.Atoi(strings.TrimSpace(cell(record, 1)))
		if seq <= 0 {
			// 自动编号必须避让同项目已出现的显式/自动序号，避免先显式 2 再自动 2 撞号。
			used := make(map[int]struct{}, len(out[sourceID])+1)
			for _, existing := range out[sourceID] {
				used[existing.Seq] = struct{}{}
			}
			for seq = len(out[sourceID]) + 1; ; seq++ {
				if _, dup := used[seq]; !dup {
					break
				}
			}
		}
		item := domain.HistoricalServiceItemInput{
			Seq:              seq,
			Category:         cell(record, 2),
			Site:             cell(record, 3),
			SiteCode:         cell(record, 4),
			Batch:            cell(record, 5),
			Requirement:      cell(record, 6),
			System:           cell(record, 7),
			SystemLevel:      cell(record, 8),
			SystemStandard:   cell(record, 9),
			TestMode:         cell(record, 10),
			Status:           cell(record, 11),
			ReportStatus:     strings.ToUpper(cell(record, 12)),
			PlannedStart:     cell(record, 13),
			PlannedEnd:       cell(record, 14),
			TeamLeadID:       cell(record, 15),
			ProjectManagerID: cell(record, 16),
			EngineerIDs:      splitImportList(cell(record, 17)),
			RequiredCodes:    splitImportList(cell(record, 18)),
		}
		out[sourceID] = append(out[sourceID], item)
	}
	if len(out) == 0 {
		return out, application.ValidationError("service_items.csv 没有有效数据行")
	}
	return out, nil
}

// cell 安全读取 CSV 行的第 index 列。
// 参数：record 为数据行，index 为列索引。
// 返回值：去空白后的单元格文本。
func cell(record []string, index int) string {
	if index >= len(record) {
		return ""
	}
	return strings.TrimSpace(record[index])
}

// splitImportList 解析以分号分隔的多值单元格。
// 参数：value 为单元格文本。
// 返回值：去空白的值列表。
func splitImportList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ";")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// revertHistoricalImportBatch 撤销一个历史导入批次。
// 参数：c 为具备 project.history.import 的请求，路径参数 id 为批次号。
// 返回值：无；批次不可撤销或项目已有后续业务记录时返回冲突。
func (h *Handler) revertHistoricalImportBatch(c *gin.Context) {
	result, err := h.service.RevertHistoricalImportBatch(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, result)
}

// reviseHistoricalProject 更正历史项目的描述性字段。
// 参数：c 为具备 project.history.import 的请求，路径参数 sourceID 为外部编号，正文为更正内容。
// 返回值：无；版本不匹配返回冲突，内容非法返回校验错误。
func (h *Handler) reviseHistoricalProject(c *gin.Context) {
	var input application.HistoricalProjectRevisionInput
	if !decode(c, &input) {
		return
	}
	project, err := h.service.ReviseHistoricalProject(c.Request.Context(), principal(c), c.Param("sourceID"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, project)
}

// getHistoricalImportSetting 返回租户的历史导入运行开关（仅项目超级管理员）。
// 参数：c 为具备 project.history.import 的已鉴权请求。
// 返回值：无；输出开关状态、版本与能力位。
func (h *Handler) getHistoricalImportSetting(c *gin.Context) {
	setting, err := h.service.GetHistoricalImportSetting(c.Request.Context(), principal(c))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, setting)
}

// putHistoricalImportSetting 由超级管理员切换租户历史导入运行开关（版本乐观锁）。
// 参数：c 为已鉴权请求，正文为 enabled 与 expected_version。
// 返回值：无；输出更新后的设置。
func (h *Handler) putHistoricalImportSetting(c *gin.Context) {
	var input struct {
		Enabled         bool   `json:"enabled"`
		ExpectedVersion uint64 `json:"expected_version"`
	}
	if !decode(c, &input) {
		return
	}
	setting, err := h.service.SetHistoricalImportSetting(c.Request.Context(), principal(c), input.Enabled, input.ExpectedVersion)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, setting)
}

// historicalProjectHeaderKeys 把各版本表头列名归一到内部字段键。
// 新版模板去掉了「客户编号」列，列数由 12 变 11，不能再按固定下标取值；
// 旧版中文与英文表头（含客户编号）仍可解析，客户编号按原值写入。
var historicalProjectHeaderKeys = map[string]string{
	"历史项目编号": "source_id", "source_id": "source_id",
	"项目名称": "name", "name": "name",
	"委托单位": "customer", "customer": "customer",
	"客户编号": "customer_id", "customer_id": "customer_id",
	"项目经理": "manager_identity_id", "项目经理身份标识": "manager_identity_id", "manager_identity_id": "manager_identity_id",
	"负责组织": "owner_org_id", "负责组织编号": "owner_org_id", "owner_org_id": "owner_org_id",
	"项目期限": "due", "due": "due",
	"团队": "team", "team": "team",
	"检测类别": "category", "category": "category",
	"原合同编号": "contract", "contract": "contract",
	"导入方式": "mode", "导入档位": "mode", "mode": "mode",
	"声明状态": "declared_status", "declared_status": "declared_status",
}

// historicalProjectColumnIndex 由匹配到的表头生成字段键到列下标的映射。
// 参数：header 为已匹配的模板表头（不含未知列）。
// 返回值：内部字段键到列下标的映射；旧模板缺少的列不出现（按空串处理）。
func historicalProjectColumnIndex(header []string) map[string]int {
	index := make(map[string]int, len(header))
	for i, name := range header {
		key, ok := historicalProjectHeaderKeys[strings.TrimSpace(name)]
		if !ok {
			continue
		}
		if _, exists := index[key]; !exists {
			index[key] = i
		}
	}
	return index
}
