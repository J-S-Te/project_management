package domain

import (
	"encoding/json"
	"testing"
	"time"
)

// TestNativeProjectSnapshotSchemaTwoExposesSourceKind 验证 schema 2 的原生项目行：
// 不伪造合同字段、始终输出归一后的来源，且不把内部身份字段泄漏成协议字段。
// 参数：t 为测试上下文。
// 返回值：无；字段集或来源归一不符时标记失败。
func TestNativeProjectSnapshotSchemaTwoExposesSourceKind(t *testing.T) {
	now := time.Now().UTC()
	projection := NewProjectProjection(Project{ID: "PJ-NATIVE", TenantID: "tenant", SourceKind: "NATIVE", SourceID: "request-1", ScopeVersion: 1,
		CustomerID: "local-unit-1", Name: "原生项目", CreatedAt: now, UpdatedAt: now}, "snapshot", nil, now)
	data, err := ProjectSnapshotLine(projection)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["contract_id"] != "" || fields["contract"] != "" {
		t.Fatalf("invented contract=%s", data)
	}
	// 内部身份字段不下发；来源维度是 schema 2 新增的协议字段。
	for _, key := range []string{"source_id", "scope_version"} {
		if _, exists := fields[key]; exists {
			t.Fatalf("internal identity leaked as protocol field %s", key)
		}
	}
	if kind, exists := fields["source_kind"]; !exists || kind != "NATIVE" {
		t.Fatalf("native source_kind=%v exists=%v wire=%s", kind, exists, data)
	}
	// report_stage 在 schema 2 内继续以空串表示"无服务项/未进入报告段"。
	if stage, exists := fields["report_stage"]; !exists || stage != "" {
		t.Fatalf("native report_stage=%v exists=%v wire=%s", stage, exists, data)
	}
}

// TestSnapshotSourceKindNormalizesLegacyAndHistorical 验证来源归一：
// 空值按合同兜底（与 projectFromRecord 一致），历史来源原样输出。
// 参数：t 为测试上下文。
// 返回值：无；归一结果不符时失败。
func TestSnapshotSourceKindNormalizesLegacyAndHistorical(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   string
	}{
		{"", "CONTRACT"},
		{"contract", "CONTRACT"},
		{" NATIVE ", "NATIVE"},
		{"HISTORICAL", "HISTORICAL"},
		{"UNKNOWN", "CONTRACT"},
	} {
		if got := normalizedSnapshotSourceKind(tc.source); got != tc.want {
			t.Fatalf("normalizedSnapshotSourceKind(%q) = %q, want %q", tc.source, got, tc.want)
		}
	}
}
