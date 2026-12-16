package application

import (
	"context"
	"fmt"
	"strings"

	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
)

// historicalPersonnelLookupPageSize 是姓名识别时单次读取人员目录的页大小（平台上限 50）。
const historicalPersonnelLookupPageSize = 50

// normalizeHistoricalMode 把业务人员可填写的中文档位/英文代码归一为内部档位代码。
// 参数：raw 为导入方式列或应用层输入。
// 返回值：内部档位代码；无法识别的值保留大写文本，交由领域校验拒绝。
func normalizeHistoricalMode(raw string) string {
	return domain.NormalizeHistoricalMode(raw)
}

// normalizeHistoricalInputModes 返回档位已归一化的输入副本，不修改调用方切片。
// 参数：inputs 为整批导入输入。
// 返回值：逐项复制且 Mode 为内部代码的输入。
func normalizeHistoricalInputModes(inputs []domain.HistoricalProjectInput) []domain.HistoricalProjectInput {
	normalized := make([]domain.HistoricalProjectInput, len(inputs))
	for index := range inputs {
		normalized[index] = inputs[index]
		normalized[index].Mode = normalizeHistoricalMode(inputs[index].Mode)
	}
	return normalized
}

// historicalPersonnelResolution 是一次姓名识别的结果：成功给出用户编号，失败给出可读原因。
type historicalPersonnelResolution struct {
	id    string
	issue string
}

// historicalPersonnelNameResolver 按姓名识别人员，并按原始输入缓存查询结果避免 N+1。
type historicalPersonnelNameResolver struct {
	directory platform.OwnerDirectory
	cache     map[string]historicalPersonnelResolution
}

// newHistoricalPersonnelNameResolver 创建人员姓名解析器。
// 参数：directory 为基础平台负责人目录；nil 时姓名识别逐行给出可读错误。
// 返回值：解析器。
func newHistoricalPersonnelNameResolver(directory platform.OwnerDirectory) *historicalPersonnelNameResolver {
	return &historicalPersonnelNameResolver{directory: directory, cache: make(map[string]historicalPersonnelResolution)}
}

// resolveIdentity 把一个人事单元格归一为内部用户编号。
// 参数：ctx 为请求上下文，raw 为输入值（用户编号或姓名）。
// 返回值：内部用户编号与行级问题；空输入返回 ("", "")。
// 已符合人员标识正则的值原样使用，不查询目录；其他值按姓名在人员目录中精确匹配。
func (r *historicalPersonnelNameResolver) resolveIdentity(ctx context.Context, raw string) (string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", ""
	}
	if domain.ValidHistoricalIdentity(value) {
		return value, ""
	}
	if cached, ok := r.cache[value]; ok {
		return cached.id, cached.issue
	}
	resolved := r.lookupByName(ctx, value)
	r.cache[value] = resolved
	return resolved.id, resolved.issue
}

// lookupByName 在人员目录中按姓名精确匹配唯一用户。
// 参数：ctx 为请求上下文，name 为去空白后的姓名。
// 返回值：唯一 UserID，或可读的行级错误（目录未配置/读取失败/找不到/重名）。
func (r *historicalPersonnelNameResolver) lookupByName(ctx context.Context, name string) historicalPersonnelResolution {
	if r.directory == nil {
		return historicalPersonnelResolution{issue: fmt.Sprintf("人员目录未配置，无法按姓名识别「%s」，请改填用户编号", name)}
	}
	page, err := r.directory.List(ctx, platform.OwnerDirectoryQuery{
		Keyword: name, Page: 1, PageSize: historicalPersonnelLookupPageSize,
	})
	if err != nil {
		// 不向浏览器透出平台内部错误细节，但必须明确提示改填用户编号，不能把姓名当 ID 放行。
		return historicalPersonnelResolution{issue: fmt.Sprintf("人员目录读取失败，无法按姓名识别「%s」，请改填用户编号", name)}
	}
	userIDs := make(map[string]struct{}, 2)
	matched := false
	for _, item := range page.Items {
		if strings.TrimSpace(item.DisplayName) != name {
			continue
		}
		matched = true
		if id := strings.TrimSpace(item.UserID); id != "" {
			userIDs[id] = struct{}{}
		}
	}
	switch len(userIDs) {
	case 1:
		for id := range userIDs {
			return historicalPersonnelResolution{id: id}
		}
	case 0:
	default:
		return historicalPersonnelResolution{issue: fmt.Sprintf("人员「%s」匹配到多个用户，请填写唯一姓名或用户编号", name)}
	}
	if matched {
		return historicalPersonnelResolution{issue: fmt.Sprintf("人员「%s」在人员目录中缺少用户编号，请改填用户编号", name)}
	}
	if page.Total > int64(len(page.Items)) {
		// 关键词命中结果跨页而首页没有同名用户，不能据此误报"找不到"。
		return historicalPersonnelResolution{issue: fmt.Sprintf("人员目录中与「%s」匹配的结果过多，无法确认唯一用户，请改填用户编号", name)}
	}
	return historicalPersonnelResolution{issue: fmt.Sprintf("未在人员目录找到「%s」，请核对姓名或改填用户编号", name)}
}

// historicalOrganizationCatalog 是一次导入校验共享的组织目录快照。
// 目录只读取一次，供负责组织编号/名称识别与停用状态提示复用。
type historicalOrganizationCatalog struct {
	directory platform.OrganizationDirectory
	loaded    bool
	loadErr   error
	truncated bool
	statuses  map[string]string
	ids       map[string]struct{}
	names     map[string]map[string]struct{}
}

// newHistoricalOrganizationCatalog 创建组织目录解析器。
// 参数：directory 为基础平台组织目录；nil 时仅允许填写符合标识格式的组织编号。
// 返回值：解析器。
func newHistoricalOrganizationCatalog(directory platform.OrganizationDirectory) *historicalOrganizationCatalog {
	return &historicalOrganizationCatalog{
		directory: directory,
		statuses:  make(map[string]string),
		ids:       make(map[string]struct{}),
		names:     make(map[string]map[string]struct{}),
	}
}

// load 读取并索引组织目录；重复调用只发一次平台请求。
// 参数：ctx 为请求上下文。
// 返回值：无；读取失败记录在 loadErr，由逐行识别给出可读错误。
func (c *historicalOrganizationCatalog) load(ctx context.Context) {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.directory == nil {
		return
	}
	page, err := c.directory.ListOrganizations(ctx)
	if err != nil {
		c.loadErr = err
		return
	}
	c.truncated = page.Truncated
	for _, item := range page.Items {
		id := strings.TrimSpace(item.OrganizationID)
		if id == "" {
			continue
		}
		c.ids[id] = struct{}{}
		c.statuses[id] = strings.ToUpper(strings.TrimSpace(item.Status))
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		if c.names[name] == nil {
			c.names[name] = make(map[string]struct{}, 1)
		}
		c.names[name][id] = struct{}{}
	}
}

// complete 判断组织目录是否已完整读取（未配置、失败或被截断都视为不完整）。
// 参数：无。
// 返回值：完整可用返回 true。
func (c *historicalOrganizationCatalog) complete() bool {
	return c.directory != nil && c.loadErr == nil && !c.truncated
}

// resolve 把负责组织单元格归一为组织编号。
// 参数：ctx 为请求上下文，raw 为输入值（组织编号或组织名称）。
// 返回值：组织编号与行级问题；空输入返回 ("", "")。
// 已知组织编号原样使用；否则按目录名称精确匹配。目录完整时未知编号/名称与重名均报错；
// 目录未配置、读取失败或不完整时，符合标识格式的编号仍原样使用，名称则提示改填组织编号。
func (c *historicalOrganizationCatalog) resolve(ctx context.Context, raw string) (string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", ""
	}
	c.load(ctx)
	if !c.complete() {
		if _, known := c.ids[value]; known {
			return value, ""
		}
		if domain.ValidHistoricalIdentity(value) {
			return value, ""
		}
		switch {
		case c.directory == nil:
			return "", fmt.Sprintf("组织目录未配置，无法按名称识别负责组织「%s」，请改填组织编号", value)
		case c.loadErr != nil:
			return "", fmt.Sprintf("组织目录读取失败，无法按名称识别负责组织「%s」，请改填组织编号", value)
		default:
			return "", fmt.Sprintf("组织目录不完整，无法按名称识别负责组织「%s」，请改填组织编号", value)
		}
	}
	if _, known := c.ids[value]; known {
		return value, ""
	}
	if matches := c.names[value]; len(matches) > 0 {
		if len(matches) == 1 {
			for id := range matches {
				return id, ""
			}
		}
		return "", fmt.Sprintf("组织名称「%s」匹配到多个组织，请填写组织编号", value)
	}
	return "", fmt.Sprintf("未在组织目录找到「%s」，请核对组织名称或改填组织编号", value)
}

// status 返回已完整读取目录中某组织的状态。
// 参数：id 为组织编号。
// 返回值：大写状态与是否存在；目录不完整时一律返回 false。
func (c *historicalOrganizationCatalog) status(id string) (string, bool) {
	if !c.complete() {
		return "", false
	}
	status, ok := c.statuses[strings.TrimSpace(id)]
	return status, ok
}

// appendHistoricalImportError 追加一条不重复的行级错误，避免同名人员重复出现时刷屏。
// 参数：errors 为当前错误列表，message 为待追加文案。
// 返回值：追加后的错误列表。
func appendHistoricalImportError(errors []string, message string) []string {
	if message == "" {
		return errors
	}
	for _, existing := range errors {
		if existing == message {
			return errors
		}
	}
	return append(errors, message)
}
