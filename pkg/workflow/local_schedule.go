package workflow

import (
	"hash/fnv"
	"strings"
	"time"
)

// localScheduleInterval 仅在本机创建固定补扫计划时降频。用完整 ID 错峰，两个副本计算相同的秒偏移。
func localScheduleInterval(queue, id string, every time.Duration) (time.Duration, time.Duration) {
	if every == time.Minute {
		switch {
		case strings.Contains(queue, "-audit-") && (id == "outbox" || id == "confirmations"):
			every = 10 * time.Minute
		case queue == "shared-ai" && id == "run-retention":
			every = 30 * time.Minute
		case queue == "shared-ai" && id == "run-recovery",
			strings.HasPrefix(queue, "shared-fulfillment-") && id == "fulfillment-recover",
			queue == "base-model" && id == "reconcile-calls",
			queue == "base-user" && id == "reconcile-oauth-apps",
			queue == "base-tenant" && id == "publish-unit-directory":
			// 优先核对这些原单和已到期待办。
		default:
			every = 5 * time.Minute
		}
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(queue + "-" + id))
	return every, time.Duration(h.Sum64()%uint64(every/time.Second)) * time.Second
}
