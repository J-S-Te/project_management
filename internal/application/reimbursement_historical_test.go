package application

import (
	"testing"

	"github.com/j-s-te/project-management/internal/domain"
)

func TestHistoricalExpensePolicyBlocksByDefault(t *testing.T) {
	reference := domain.ExpenseProjectReference{Eligible: true, ReasonCodes: []string{}}
	project := domain.Project{SourceKind: "HISTORICAL"}
	got := applyHistoricalExpensePolicy(reference, project, false)
	if got.Eligible {
		t.Fatal("历史项目默认不得进入报销链")
	}
	found := false
	for _, reason := range got.ReasonCodes {
		if reason == "HISTORICAL_PROJECT_EXPENSE_DISABLED" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reason codes = %v, want HISTORICAL_PROJECT_EXPENSE_DISABLED", got.ReasonCodes)
	}
}

func TestHistoricalExpensePolicyAllowsWhenEnabled(t *testing.T) {
	reference := domain.ExpenseProjectReference{Eligible: true, ReasonCodes: []string{}}
	project := domain.Project{SourceKind: "HISTORICAL"}
	got := applyHistoricalExpensePolicy(reference, project, true)
	if !got.Eligible || len(got.ReasonCodes) != 0 {
		t.Fatalf("显式放开后应保持可报销：%+v", got)
	}
}

func TestHistoricalExpensePolicyIgnoresOtherSources(t *testing.T) {
	for _, kind := range []string{"CONTRACT", "NATIVE"} {
		reference := domain.ExpenseProjectReference{Eligible: true, ReasonCodes: []string{}}
		got := applyHistoricalExpensePolicy(reference, domain.Project{SourceKind: kind}, false)
		if !got.Eligible || len(got.ReasonCodes) != 0 {
			t.Fatalf("%s 不应受历史项目报销开关影响：%+v", kind, got)
		}
	}
}
