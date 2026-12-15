package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/j-s-te/project-management/internal/application"
)

// historicalReportMultipartRequest 构造历史报告补传的 multipart 请求。
// 参数：t 为测试上下文，fileName 为空表示不携带 file 字段，content 为文件内容。
// 返回值：已设置 multipart Content-Type 的请求。
func historicalReportMultipartRequest(t *testing.T, fileName string, content []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("item_id", "SI-HIST-1"); err != nil {
		t.Fatal(err)
	}
	if fileName != "" {
		part, err := writer.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/history-import/report-files", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

// TestUploadHistoricalReportFileRejectsMissingEmptyAndOversizeFile 验证 multipart 读取阶段的
// 可读错误：缺少文件/空文件 422，超过 20 MiB 413，均不进入业务层。
func TestUploadHistoricalReportFileRejectsMissingEmptyAndOversizeFile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &Handler{}
	cases := []struct {
		name     string
		request  *http.Request
		wantCode int
		want     string
	}{
		{name: "missing file", request: historicalReportMultipartRequest(t, "", nil), wantCode: http.StatusUnprocessableEntity, want: "请选择要补传的报告文件"},
		{name: "empty file", request: historicalReportMultipartRequest(t, "empty.pdf", nil), wantCode: http.StatusUnprocessableEntity, want: "报告文件不能为空"},
		{name: "oversize file", request: historicalReportMultipartRequest(t, "big.pdf", bytes.Repeat([]byte("a"), int(application.MaxHistoricalReportFileBytes)+1)), wantCode: http.StatusRequestEntityTooLarge, want: "报告文件大小不能超过 20MB"},
	}
	for _, testCase := range cases {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = testCase.request
		handler.uploadHistoricalReportFile(c)
		if recorder.Code != testCase.wantCode || !strings.Contains(recorder.Body.String(), testCase.want) {
			t.Fatalf("%s: status=%d body=%s, want %d containing %q", testCase.name, recorder.Code, recorder.Body.String(), testCase.wantCode, testCase.want)
		}
	}
}
