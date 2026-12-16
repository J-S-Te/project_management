package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
)

// historicalNameDirectory 是人员目录替身：按姓名返回预置页并记录每次查询。
type historicalNameDirectory struct {
	pages   map[string]platform.OwnerDirectoryPage
	err     error
	queries []platform.OwnerDirectoryQuery
}

func (d *historicalNameDirectory) List(_ context.Context, query platform.OwnerDirectoryQuery) (platform.OwnerDirectoryPage, error) {
	d.queries = append(d.queries, query)
	if d.err != nil {
		return platform.OwnerDirectoryPage{}, d.err
	}
	return d.pages[query.Keyword], nil
}

// historicalOrganizationDirectory 是组织目录替身：记录调用次数并支持失败注入。
type historicalOrganizationDirectory struct {
	items []platform.OrganizationDirectoryItem
	err   error
	calls int
}

func (d *historicalOrganizationDirectory) ListOrganizations(context.Context) (platform.OrganizationDirectoryPage, error) {
	d.calls++
	if d.err != nil {
		return platform.OrganizationDirectoryPage{}, d.err
	}
	return platform.OrganizationDirectoryPage{Items: d.items, Total: len(d.items)}, nil
}

// historicalNamePage 构造只含给定用户的目录页。
func historicalNamePage(users ...platform.OwnerDirectoryUser) platform.OwnerDirectoryPage {
	return platform.OwnerDirectoryPage{Items: users, Page: 1, PageSize: historicalPersonnelLookupPageSize, Total: int64(len(users))}
}

// importHistoricalPlans 提交一条输入并返回仓储记录的计划，用于观察归一后的内部标识。
func importHistoricalPlans(t *testing.T, service *Service, input domain.HistoricalProjectInput) []domain.HistoricalProjectPlan {
	t.Helper()
	repo, ok := service.Repo.(*historicalImportRepo)
	if !ok {
		t.Fatal("test repository must be *historicalImportRepo")
	}
	if _, err := service.ImportHistoricalImport(context.Background(), historicalImportPrincipal(), "key-1", "content-hash", []domain.HistoricalProjectInput{input}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(repo.plans) != 1 {
		t.Fatalf("recorded plans = %d", len(repo.plans))
	}
	return repo.plans
}

// historicalRowErrors 合并首行错误以便断言可读文案。
func historicalRowErrors(preview HistoricalImportPreview) string {
	if len(preview.Rows) == 0 {
		return ""
	}
	return strings.Join(preview.Rows[0].Errors, "；")
}

func TestNormalizeHistoricalModeAcceptsChineseAliasesAndEnglishCodes(t *testing.T) {
	cases := map[string]string{
		"已完结":          domain.HistoricalModeArchived,
		"进行中":          domain.HistoricalModeTakeover,
		"接管":           domain.HistoricalModeTakeover,
		"进行中接管":        domain.HistoricalModeTakeover,
		"已终止":          domain.HistoricalModeTerminated,
		"仅展示":          domain.HistoricalModeDisplayOnly,
		"archived":     domain.HistoricalModeArchived,
		" takeover ":   domain.HistoricalModeTakeover,
		"TERMINATED":   domain.HistoricalModeTerminated,
		"display_only": domain.HistoricalModeDisplayOnly,
	}
	for raw, want := range cases {
		if got := normalizeHistoricalMode(raw); got != want {
			t.Fatalf("normalizeHistoricalMode(%q)=%q want %q", raw, got, want)
		}
	}
}

func TestImportHistoricalImportNormalizesChineseModeBeforeValidationAndStorage(t *testing.T) {
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	input := historicalImportInput()
	input.Mode = "已完结"
	plans := importHistoricalPlans(t, service, input)
	if plans[0].Mode != domain.HistoricalModeArchived {
		t.Fatalf("plan mode=%q want %q", plans[0].Mode, domain.HistoricalModeArchived)
	}
	if plans[0].Project.Status != domain.ProjectStatusCompleted {
		t.Fatalf("project status=%q want %q", plans[0].Project.Status, domain.ProjectStatusCompleted)
	}
}

func TestPreviewHistoricalImportResolvesPersonnelNamesAndCachesLookups(t *testing.T) {
	directory := &historicalNameDirectory{pages: map[string]platform.OwnerDirectoryPage{
		"张三": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-zhang", DisplayName: " 张三 "}),
		"李四": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-li", DisplayName: "李四"}),
		"王五": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-wang", DisplayName: "王五"}),
	}}
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, Personnel: directory}
	input := historicalImportInput()
	input.ManagerIdentityID = "张三"
	input.Items[0].TeamLeadID = "李四"
	input.Items[0].ProjectManagerID = "张三"
	input.Items[0].EngineerIDs = []string{"王五"}
	plans := importHistoricalPlans(t, service, input)
	if got := plans[0].Project.ManagerIdentityID; got != "u-zhang" {
		t.Fatalf("project manager=%q want u-zhang", got)
	}
	if got := plans[0].Project.Manager; got != "u-zhang" {
		t.Fatalf("project manager display=%q want u-zhang", got)
	}
	item := plans[0].Items[0]
	if item.TeamLeadID != "u-li" || item.ProjectManagerID != "u-zhang" || len(item.EngineerIDs) != 1 || item.EngineerIDs[0] != "u-wang" {
		t.Fatalf("item personnel=%+v", item)
	}
	counts := map[string]int{}
	for _, query := range directory.queries {
		counts[query.Keyword]++
		if query.Page != 1 || query.PageSize != historicalPersonnelLookupPageSize {
			t.Fatalf("query page=%d size=%d", query.Page, query.PageSize)
		}
	}
	if len(directory.queries) != 3 || counts["张三"] != 1 {
		t.Fatalf("lookup queries=%+v counts=%v", directory.queries, counts)
	}
}

func TestPreviewHistoricalImportReportsAmbiguousPersonnelName(t *testing.T) {
	directory := &historicalNameDirectory{pages: map[string]platform.OwnerDirectoryPage{
		"张三": historicalNamePage(
			platform.OwnerDirectoryUser{UserID: "u-zhang-1", DisplayName: "张三"},
			platform.OwnerDirectoryUser{UserID: "u-zhang-2", DisplayName: " 张三 "},
		),
	}}
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, Personnel: directory}
	input := historicalImportInput()
	input.ManagerIdentityID = "张三"
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("ambiguous name must stay a row error, got call error: %v", err)
	}
	if preview.Invalid != 1 {
		t.Fatalf("preview = %+v", preview)
	}
	text := historicalRowErrors(preview)
	if !strings.Contains(text, "人员「张三」匹配到多个用户") || !strings.Contains(text, "用户编号") {
		t.Fatalf("errors = %q", text)
	}
	if len(directory.queries) != 1 {
		t.Fatalf("queries = %d want 1", len(directory.queries))
	}
}

func TestPreviewHistoricalImportReportsMissingPersonnelName(t *testing.T) {
	directory := &historicalNameDirectory{pages: map[string]platform.OwnerDirectoryPage{
		"张三": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-other", DisplayName: "张三丰"}),
	}}
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, Personnel: directory}
	input := historicalImportInput()
	input.ManagerIdentityID = "张三"
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected call error: %v", err)
	}
	if preview.Invalid != 1 {
		t.Fatalf("preview = %+v", preview)
	}
	text := historicalRowErrors(preview)
	if !strings.Contains(text, "未在人员目录找到「张三」") || !strings.Contains(text, "用户编号") {
		t.Fatalf("errors = %q", text)
	}
}

func TestPreviewHistoricalImportReportsPersonnelDirectoryUnavailable(t *testing.T) {
	for name, tc := range map[string]struct {
		directory platform.OwnerDirectory
		want      string
	}{
		"not configured": {directory: nil, want: "人员目录未配置"},
		"call failed":    {directory: &historicalNameDirectory{err: errors.New("private upstream")}, want: "人员目录读取失败"},
	} {
		t.Run(name, func(t *testing.T) {
			service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, Personnel: tc.directory}
			input := historicalImportInput()
			input.ManagerIdentityID = "张三"
			preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
			if err != nil {
				t.Fatalf("directory failure must stay a row error, got call error: %v", err)
			}
			if preview.Invalid != 1 {
				t.Fatalf("preview = %+v", preview)
			}
			text := historicalRowErrors(preview)
			if !strings.Contains(text, tc.want) || !strings.Contains(text, "用户编号") {
				t.Fatalf("errors = %q", text)
			}
			if strings.Contains(text, "private upstream") {
				t.Fatalf("errors leaked upstream detail: %q", text)
			}
			if strings.Contains(text, "含非法字符") {
				t.Fatalf("name must not be validated as an identity: %q", text)
			}
		})
	}
}

func TestPreviewHistoricalImportSkipsPersonnelDirectoryForIdentifiersAndUnfilledFields(t *testing.T) {
	directory := &historicalNameDirectory{err: errors.New("directory must not be called")}
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, Personnel: directory}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{historicalImportInput()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Valid != 1 || preview.Invalid != 0 {
		t.Fatalf("preview = %+v", preview)
	}
	if len(directory.queries) != 0 {
		t.Fatalf("directory queried for existing IDs/unfilled fields: %+v", directory.queries)
	}
}

func TestPreviewHistoricalImportResolvesOrganizationNameAndKeepsKnownID(t *testing.T) {
	for _, rawOrg := range []string{"某组织", "org-1"} {
		directory := &historicalOrganizationDirectory{items: []platform.OrganizationDirectoryItem{
			{OrganizationID: "org-1", Name: "某组织", Status: "ACTIVE"},
		}}
		service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, OrganizationDirectory: directory}
		input := historicalImportInput()
		input.OwnerOrgID = rawOrg
		plans := importHistoricalPlans(t, service, input)
		if got := plans[0].Project.OwnerOrgID; got != "org-1" {
			t.Fatalf("owner org for %q = %q want org-1", rawOrg, got)
		}
		if directory.calls != 1 {
			t.Fatalf("organization directory calls for %q = %d want 1", rawOrg, directory.calls)
		}
	}
}

func TestPreviewHistoricalImportRejectsUnknownOrganizationName(t *testing.T) {
	for _, rawOrg := range []string{"不存在的组织", "org-unknown"} {
		directory := &historicalOrganizationDirectory{items: []platform.OrganizationDirectoryItem{
			{OrganizationID: "org-1", Name: "某组织", Status: "ACTIVE"},
		}}
		service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, OrganizationDirectory: directory}
		input := historicalImportInput()
		input.OwnerOrgID = rawOrg
		preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
		if err != nil {
			t.Fatalf("unknown organization %q must stay a row error, got call error: %v", rawOrg, err)
		}
		if preview.Invalid != 1 {
			t.Fatalf("owner org %q preview = %+v", rawOrg, preview)
		}
		text := historicalRowErrors(preview)
		if !strings.Contains(text, "未在组织目录找到「"+rawOrg+"」") || !strings.Contains(text, "组织编号") {
			t.Fatalf("owner org %q errors = %q", rawOrg, text)
		}
	}
}

func TestPreviewHistoricalImportReportsAmbiguousOrganizationName(t *testing.T) {
	directory := &historicalOrganizationDirectory{items: []platform.OrganizationDirectoryItem{
		{OrganizationID: "org-1", Name: "同一组织", Status: "ACTIVE"},
		{OrganizationID: "org-2", Name: "同一组织", Status: "ACTIVE"},
	}}
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, OrganizationDirectory: directory}
	input := historicalImportInput()
	input.OwnerOrgID = "同一组织"
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected call error: %v", err)
	}
	if preview.Invalid != 1 || !strings.Contains(historicalRowErrors(preview), "组织名称「同一组织」匹配到多个组织") {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestPreviewHistoricalImportReportsOrganizationDirectoryUnavailable(t *testing.T) {
	// 目录未配置：姓名必须报错并提示改填组织编号，不能静默通过。
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true}
	input := historicalImportInput()
	input.OwnerOrgID = "某组织"
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected call error: %v", err)
	}
	text := historicalRowErrors(preview)
	if preview.Invalid != 1 || !strings.Contains(text, "组织目录未配置") || !strings.Contains(text, "组织编号") {
		t.Fatalf("preview = %+v", preview)
	}

	// 目录读取失败：同样只落到行级错误，不透出平台内部错误。
	failing := &historicalOrganizationDirectory{err: errors.New("private upstream")}
	service = &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, OrganizationDirectory: failing}
	preview, err = service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected call error: %v", err)
	}
	text = historicalRowErrors(preview)
	if preview.Invalid != 1 || !strings.Contains(text, "组织目录读取失败") || !strings.Contains(text, "组织编号") {
		t.Fatalf("preview = %+v", preview)
	}
	if strings.Contains(text, "private upstream") {
		t.Fatalf("errors leaked upstream detail: %q", text)
	}

	// 目录未配置时，本来就符合标识格式的组织编号仍按原样使用，不破坏既有部署。
	idInput := historicalImportInput()
	idInput.OwnerOrgID = "org-1"
	if preview, err = service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{idInput}); err != nil || preview.Valid != 1 {
		t.Fatalf("existing org ID must still pass without directory: preview=%+v err=%v", preview, err)
	}
}

func TestPreviewHistoricalImportResolvesOrganizationNameBeforeScopeCheck(t *testing.T) {
	directory := &historicalOrganizationDirectory{items: []platform.OrganizationDirectoryItem{
		{OrganizationID: "org-1", Name: "某组织", Status: "ACTIVE"},
	}}
	service := &Service{Repo: &historicalImportRepo{}, HistoricalImportEnabled: true, OrganizationDirectory: directory}
	principal := historicalImportPrincipal()
	principal.DataScopes = []platform.DataScope{{ScopeType: "ORG", ScopeID: "org-1"}}
	input := historicalImportInput()
	input.OwnerOrgID = "某组织"
	preview, err := service.PreviewHistoricalImport(context.Background(), principal, []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Valid != 1 || preview.Invalid != 0 {
		t.Fatalf("organization name must be resolved before scope check: %+v", preview)
	}
}

func TestPreviewHistoricalTakeoverAcceptsChineseModeAndResolvedPersonnelNames(t *testing.T) {
	directory := &historicalNameDirectory{pages: map[string]platform.OwnerDirectoryPage{
		"张三": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-manager", DisplayName: "张三"}),
		"李四": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-lead", DisplayName: "李四"}),
		"王五": historicalNamePage(platform.OwnerDirectoryUser{UserID: "u-engineer", DisplayName: "王五"}),
	}}
	service := &Service{
		Repo: &historicalImportRepo{capabilities: []domain.Capability{
			{ResourceID: "u-manager", Status: "ACTIVE"},
			{ResourceID: "u-lead", Status: "ACTIVE"},
			{ResourceID: "u-engineer", Status: "ACTIVE"},
		}},
		HistoricalImportEnabled: true,
		Personnel:               directory,
	}
	input := historicalTakeoverInput()
	input.Mode = "进行中"
	input.ManagerIdentityID = "张三"
	input.Items[0].TeamLeadID = "李四"
	input.Items[0].ProjectManagerID = "张三"
	input.Items[0].EngineerIDs = []string{"王五"}
	preview, err := service.PreviewHistoricalImport(context.Background(), historicalImportPrincipal(), []domain.HistoricalProjectInput{input})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if preview.Valid != 1 || preview.Invalid != 0 {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Rows[0].Mode != domain.HistoricalModeTakeover {
		t.Fatalf("row mode=%q want %q", preview.Rows[0].Mode, domain.HistoricalModeTakeover)
	}
	if preview.Rows[0].DerivedStatus != domain.ProjectStatusInProgress {
		t.Fatalf("derived status=%q", preview.Rows[0].DerivedStatus)
	}
	counts := map[string]int{}
	for _, query := range directory.queries {
		counts[query.Keyword]++
	}
	if len(directory.queries) != 3 || counts["张三"] != 1 {
		t.Fatalf("lookup queries=%+v counts=%v", directory.queries, counts)
	}
}
