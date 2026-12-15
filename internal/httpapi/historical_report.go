package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/j-s-te/project-management/internal/application"
)

// maxHistoricalReportRequestBytes 限制整个 multipart 请求体（20 MiB 文件 + 表单开销），
// 在 FormFile/ParseMultipartForm 之前生效，避免超大请求先落盘再被拒绝。
const maxHistoricalReportRequestBytes = application.MaxHistoricalReportFileBytes + 1<<20

// getHistoricalImportRecord 返回历史项目来自哪个导入批次。
// 参数：c 为具备 project.history.import 的请求，路径参数 sourceID 为外部历史项目编号。
// 返回值：无；输出 {source_id, project_id, batch_id, mode, imported_at, status}；无记录或范围外 404。
func (h *Handler) getHistoricalImportRecord(c *gin.Context) {
	record, err := h.service.GetHistoricalImportRecord(c.Request.Context(), principal(c), c.Param("sourceID"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusOK, record)
}

// uploadHistoricalReportFile 为已归档的历史报告补传文件。
// 参数：c 为具备 project.history.import 的 multipart 请求，字段 item_id 为服务项内部编号，file 为 PDF/PNG/JPEG 文件。
// 返回值：无；成功 201 输出 {item_id, file_id, file_name, size, sha256}。
func (h *Handler) uploadHistoricalReportFile(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxHistoricalReportRequestBytes)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(c, http.StatusRequestEntityTooLarge, "PM_FILE_TOO_LARGE", "报告文件大小不能超过 20MB")
			return
		}
		writeServiceError(c, application.ValidationError("请选择要补传的报告文件"))
		return
	}
	defer file.Close()
	if header.Size > application.MaxHistoricalReportFileBytes {
		writeError(c, http.StatusRequestEntityTooLarge, "PM_FILE_TOO_LARGE", "报告文件大小不能超过 20MB")
		return
	}
	if header.Size == 0 {
		writeServiceError(c, application.ValidationError("报告文件不能为空"))
		return
	}
	result, err := h.service.UploadHistoricalReportFile(c.Request.Context(), principal(c), c.PostForm("item_id"), c.GetHeader("X-Request-ID"), header.Filename, header.Header.Get("Content-Type"), file)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writeData(c, http.StatusCreated, result)
}
