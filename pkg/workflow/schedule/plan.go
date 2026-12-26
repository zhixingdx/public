// Package schedule 提供 Yimoka 读取的服务级计划声明。生成时只解析 Go 语法，不执行服务方法。
package schedule

import "time"

// Plan 描述一项内置周期职责。Workflow 和 Polling 二选一。
// 固定参数仅用于区分同一 Workflow 承担的不同职责，不传业务对象或凭据。
type Plan struct {
	ID          string
	Description string
	Workflow    any
	Interval    time.Duration
	Cron        string
	Args        []any
	Polling     *Polling
}

// Polling 的 Source 必须引用用例上返回 polling.Source[T] 的无参方法。
// 每轮单独构造候选来源，生成的 Activity 在租户上下文中处理各项。
type Polling struct {
	Source      any
	BatchSize   int
	Concurrency int
	PerTenant   int
	ItemTimeout time.Duration
}
