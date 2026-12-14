package mysql

import "gorm.io/gorm"

// historicalDisplayOnlyPredicate 是"仅展示历史项目不进统计与监控"的唯一 SQL 口径。
// 只登记主档、数据不完备的历史项目（DISPLAY_ONLY）可以出现在项目列表与详情，
// 但不得进入看板计数、项目快照与在途监控，否则会把不可信数据算进经营指标。
const historicalDisplayOnlyPredicate = "NOT (pm_project.source_kind = 'HISTORICAL' AND pm_project.historical_mode = 'DISPLAY_ONLY')"

// applyHistoricalStatisticsExclusion 为统计类查询追加仅展示历史项目的排除条件。
// 参数：query 为以 pm_project 为基表的统计查询。
// 返回值：追加排除条件后的查询；列表/详情查询不得调用本函数。
func applyHistoricalStatisticsExclusion(query *gorm.DB) *gorm.DB {
	return query.Where(historicalDisplayOnlyPredicate)
}
