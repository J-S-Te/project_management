package application

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/j-s-te/project-management/internal/domain"
	"github.com/j-s-te/project-management/internal/platform"
)

// MaxHistoricalReportFileBytes 是历史报告补传文件的大小上限（20 MiB），
// 与统一文件网关的 evidence 上限保持一致。
const MaxHistoricalReportFileBytes int64 = 20 << 20

// HistoricalImportRecord 是历史项目对应的导入批次记录。
// imported_at 取批次 created_at，status 取批次状态。
type HistoricalImportRecord struct {
	SourceID   string    `json:"source_id"`
	ProjectID  string    `json:"project_id"`
	BatchID    string    `json:"batch_id"`
	Mode       string    `json:"mode"`
	ImportedAt time.Time `json:"imported_at"`
	Status     string    `json:"status"`
}

// HistoricalImportRecordReader 按外部历史项目编号读取导入批次记录。
type HistoricalImportRecordReader interface {
	FindHistoricalImportRecord(context.Context, string, string, platform.ScopeFilter) (HistoricalImportRecord, error)
}

// HistoricalReportFileUploadResult 是历史报告补传成功后的文件回执。
type HistoricalReportFileUploadResult struct {
	ItemID   string `json:"item_id"`
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	Size     uint64 `json:"size"`
	SHA256   string `json:"sha256"`
}

// historicalReportFileRepository 把补传文件挂到历史服务项当前有效报告版本。
type historicalReportFileRepository interface {
	AttachHistoricalReportFile(context.Context, string, string, domain.ReportArtifactInput, time.Time) error
}

// GetHistoricalImportRecord 返回当前租户、当前数据范围内某个历史项目来自哪个导入批次。
// 参数：ctx 为请求，p 为真实主体，sourceID 为外部历史项目编号。
// 返回值：导入记录；无记录或超出数据范围统一返回 ErrNotFound，避免泄漏项目存在性。
func (s *Service) GetHistoricalImportRecord(ctx context.Context, p platform.Principal, sourceID string) (HistoricalImportRecord, error) {
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return HistoricalImportRecord{}, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return HistoricalImportRecord{}, err
	}
	trimmed := strings.TrimSpace(sourceID)
	if !domain.ValidHistoricalSourceID(trimmed) {
		return HistoricalImportRecord{}, ValidationError("历史项目编号不合法")
	}
	reader, ok := s.Repo.(HistoricalImportRecordReader)
	if !ok {
		return HistoricalImportRecord{}, fmt.Errorf("historical import record reader unavailable")
	}
	return reader.FindHistoricalImportRecord(ctx, p.TenantID, trimmed, filter)
}

// UploadHistoricalReportFile 为已归档的历史报告补传文件，不改变服务项状态也不写交付事件。
// 参数：ctx 为请求，p 为真实主体，itemID 为服务项内部编号，requestID 为上传幂等键，
// fileName/mimeType 为上传文件信息，content 为文件内容。
// 返回值：文件回执；权限、范围、历史项目/归档前置条件、文件类型或存储失败时返回可读错误。
func (s *Service) UploadHistoricalReportFile(ctx context.Context, p platform.Principal, itemID, requestID, fileName, mimeType string, content io.Reader) (HistoricalReportFileUploadResult, error) {
	if !s.HistoricalImportEnabled {
		return HistoricalReportFileUploadResult{}, PreconditionError("历史项目导入未启用")
	}
	if !s.HistoricalImportRuntimeEnabled(ctx, p.TenantID) {
		return HistoricalReportFileUploadResult{}, PreconditionError("历史项目导入未开启，请超级管理员在项目管理页开启")
	}
	if !p.Has(HistoricalImportPermission) || !mayCreateProject(p) {
		return HistoricalReportFileUploadResult{}, ErrForbidden
	}
	filter, err := authorizeProjectScope(p, HistoricalImportPermission)
	if err != nil {
		return HistoricalReportFileUploadResult{}, err
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" || len(itemID) > 64 {
		return HistoricalReportFileUploadResult{}, ValidationError("服务项标识不合法")
	}
	fileName = strings.TrimSpace(fileName)
	if fileName == "" || len([]rune(fileName)) > 255 {
		return HistoricalReportFileUploadResult{}, ValidationError("报告文件名必填且不超过 255 个字符")
	}
	mime := normalizeReportFileMIME(mimeType)
	if !allowedReportFileMIME(mime) {
		return HistoricalReportFileUploadResult{}, ValidationError("报告文件仅支持 PDF、PNG 或 JPEG")
	}
	item, err := s.Repo.GetServiceItem(ctx, filter, itemID)
	if err != nil {
		return HistoricalReportFileUploadResult{}, err
	}
	project, err := s.Repo.GetProject(ctx, filter, item.ProjectID)
	if err != nil {
		return HistoricalReportFileUploadResult{}, err
	}
	if project.SourceKind != "HISTORICAL" {
		return HistoricalReportFileUploadResult{}, PreconditionError("仅历史导入项目支持补传归档报告文件")
	}
	if strings.ToUpper(strings.TrimSpace(item.ReportStatus)) != domain.ReportPhaseArchived {
		return HistoricalReportFileUploadResult{}, PreconditionError("仅已归档的历史报告可补传文件")
	}
	if s.EvidenceFiles == nil {
		return HistoricalReportFileUploadResult{}, ReasonError{Kind: ErrServiceTimeout, Reason: "统一文件网关未配置，暂时无法上传报告文件"}
	}
	// 直接调用统一文件网关而不是复用 UploadEvidence：后者要求 project.report.prepare，
	// 而历史报告补传的授权口径是历史导入权限 + 建项角色 + 项目数据范围。
	artifact, err := s.EvidenceFiles.UploadEvidence(ctx, strings.TrimSpace(requestID), itemID, "REPORT", fileName, mime, content)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("historical report file upload failed", "item_id", itemID, "error", err)
		}
		return HistoricalReportFileUploadResult{}, ReasonError{Kind: ErrServiceTimeout, Reason: "报告文件上传失败，请稍后重试"}
	}
	if err = normalizeFileEvidence(&artifact, "报告"); err != nil {
		return HistoricalReportFileUploadResult{}, err
	}
	if artifact.Size > uint64(MaxHistoricalReportFileBytes) {
		return HistoricalReportFileUploadResult{}, ValidationError("报告文件大小不能超过 20MB")
	}
	artifact.MIME = normalizeReportFileMIME(artifact.MIME)
	if !allowedReportFileMIME(artifact.MIME) {
		return HistoricalReportFileUploadResult{}, ValidationError("报告文件仅支持 PDF、PNG 或 JPEG")
	}
	repo, ok := s.Repo.(historicalReportFileRepository)
	if !ok {
		return HistoricalReportFileUploadResult{}, fmt.Errorf("historical report file repository unavailable")
	}
	if err = repo.AttachHistoricalReportFile(ctx, p.TenantID, itemID, artifact, time.Now().UTC()); err != nil {
		return HistoricalReportFileUploadResult{}, err
	}
	return HistoricalReportFileUploadResult{
		ItemID: itemID, FileID: artifact.FileID, FileName: artifact.FileName,
		Size: artifact.Size, SHA256: artifact.SHA256,
	}, nil
}

// normalizeReportFileMIME 归一化上传文件的媒体类型（去参数、小写）。
// 参数：mimeType 为客户端或网关给出的类型。
// 返回值：归一化后的媒体类型。
func normalizeReportFileMIME(mimeType string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
}

// allowedReportFileMIME 判断媒体类型是否属于历史报告允许的 PDF/PNG/JPEG。
// 参数：mimeType 为已归一化的媒体类型。
// 返回值：允许返回 true。
func allowedReportFileMIME(mimeType string) bool {
	switch mimeType {
	case "application/pdf", "image/png", "image/jpeg":
		return true
	default:
		return false
	}
}
