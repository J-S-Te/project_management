package httpapi

import (
	"strings"
	"testing"
)

// TestParseHistoricalImportCSVRejectsRowOverflow 验证数据行数上限在读取阶段生效，
// 避免 2MB 文件先构造出百万行结构体再被应用层拒绝。
func TestParseHistoricalImportCSVRejectsRowOverflow(t *testing.T) {
	content := []byte("a,b\n" + strings.Repeat("1,2\n", 3))
	if _, _, err := parseImportCSV(content, [][]string{{"a", "b"}}, 2); err == nil {
		t.Fatal("want row overflow rejection")
	}
	rows, _, err := parseImportCSV(content, [][]string{{"a", "b"}}, 3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
}

// TestParseHistoricalImportCSVCellLimit 回归既有单格长度限制仍然生效。
func TestParseHistoricalImportCSVRejectsOversizeCell(t *testing.T) {
	content := []byte("a,b\n" + strings.Repeat("x", 2001) + ",2\n")
	if _, _, err := parseImportCSV(content, [][]string{{"a", "b"}}, 10); err == nil {
		t.Fatal("want oversize cell rejection")
	}
}
