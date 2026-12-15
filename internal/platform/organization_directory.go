package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// organizationDirectoryPath 是平台内部组织目录接口路径（机器范围 owner_directory.read）。
const organizationDirectoryPath = "/api/v1/internal/organization-directory"

// OrganizationDirectoryItem 是组织目录中的一项（仅 id、名称、状态）。
type OrganizationDirectoryItem struct {
	OrganizationID string `json:"organization_id"`
	Name           string `json:"name"`
	Status         string `json:"status"`
}

// OrganizationDirectoryPage 是组织目录的有限返回。
type OrganizationDirectoryPage struct {
	Items     []OrganizationDirectoryItem
	Total     int
	Truncated bool
}

// OrganizationDirectory 读取基础平台组织目录，用于提示负责组织是否已撤销/不存在。
// 未配置集成时实现为 nil（调用方据此跳过提示，不阻断导入）。
type OrganizationDirectory interface {
	ListOrganizations(context.Context) (OrganizationDirectoryPage, error)
}

type organizationDirectoryClient struct {
	service  *serviceClient
	endpoint string
	scope    string
}

// NewOrganizationDirectory 复用 owner-directory 的机器凭据访问内部组织目录。
// 参数：baseURL 为平台基址，endpoint 为可选覆盖，clientID/clientSecret/scope 为机器凭据。
// 返回值：配置不完整时返回 nil（未开通集成）。
func NewOrganizationDirectory(baseURL, endpoint, clientID, clientSecret, scope string) OrganizationDirectory {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" && baseURL != "" {
		endpoint = baseURL + organizationDirectoryPath
	}
	if baseURL == "" || endpoint == "" || strings.TrimSpace(clientID) == "" || clientSecret == "" {
		return nil
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = ownerDirectoryScope
	}
	return &organizationDirectoryClient{service: newServiceClient(baseURL, clientID, clientSecret), endpoint: endpoint, scope: scope}
}

// ListOrganizations 读取当前租户的组织目录（id/名称/状态）。
// 参数：ctx 为请求上下文。
// 返回值：组织目录页；非 200 或响应异常返回错误。
func (c *organizationDirectoryClient) ListOrganizations(ctx context.Context) (OrganizationDirectoryPage, error) {
	token, err := c.service.token(ctx, c.scope)
	if err != nil {
		return OrganizationDirectoryPage{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint, nil)
	if err != nil {
		return OrganizationDirectoryPage{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	response, err := c.service.client.Do(request)
	if err != nil {
		return OrganizationDirectoryPage{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return OrganizationDirectoryPage{}, fmt.Errorf("platform organization directory returned %d", response.StatusCode)
	}
	var envelope struct {
		Code string `json:"code"`
		Data struct {
			Items     []OrganizationDirectoryItem `json:"items"`
			Total     int                         `json:"total"`
			Truncated bool                        `json:"truncated"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maximumOwnerDirectoryRespBytes)).Decode(&envelope); err != nil {
		return OrganizationDirectoryPage{}, fmt.Errorf("decode organization directory response: %w", err)
	}
	if envelope.Code != "OK" {
		return OrganizationDirectoryPage{}, fmt.Errorf("platform organization directory returned %s", envelope.Code)
	}
	return OrganizationDirectoryPage{Items: envelope.Data.Items, Total: envelope.Data.Total, Truncated: envelope.Data.Truncated}, nil
}
