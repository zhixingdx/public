package tenantvalidity

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// 标签只使用固定枚举。避免暴露原始凭证、范围、租户或用户，也不在热路径创建标签。
var events = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "oipivot_tenant_validity_events_total",
	Help: "Tenant validity middleware events by listener, mode and event.",
}, []string{"listener", "mode", "event"})
var issueSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name: "oipivot_tenant_validity_issue_seconds",
	Help: "Time spent checking the authority response including the RPC.",
}, []string{"listener", "mode"})

type gateMetrics struct {
	counters map[string]prometheus.Counter
	seconds  prometheus.Observer
}

func newMetrics(listener string, observe bool) *gateMetrics {
	mode := "enforce"
	if observe {
		mode = "observe"
	}
	m := &gateMetrics{counters: make(map[string]prometheus.Counter), seconds: issueSeconds.WithLabelValues(listener, mode)}
	for _, event := range []string{"verified", "evicted", "expired", "missing", "reused", "sampled_out", "coalesced", "issued", "timeout", "observed_rejection", "rejected"} {
		m.counters[event] = events.WithLabelValues(listener, mode, event)
	}
	return m
}

func (m *gateMetrics) count(event string) {
	if m != nil {
		m.counters[event].Inc()
	}
}
func (m *gateMetrics) duration(d time.Duration) {
	if m != nil {
		m.seconds.Observe(d.Seconds())
	}
}
