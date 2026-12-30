// Package workflow 提供用于处理 Temporal 工作流和活动的功能
package workflow

import (
	"time"

	"github.com/zhixingdx/public/pkg/logger/kratoslog"

	"github.com/zhixingdx/public/api/config/v1"
	"go.temporal.io/sdk/client"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
)

type TemporalLogger struct {
	logger *log.Helper
}

func (l *TemporalLogger) Debug(msg string, keyvals ...interface{}) {
	l.logger.Debug(msg, keyvals)
}

func (l *TemporalLogger) Info(msg string, keyvals ...interface{}) {
	l.logger.Info(msg, keyvals)
}

func (l *TemporalLogger) Warn(msg string, keyvals ...interface{}) {
	l.logger.Warn(msg, keyvals)
}

func (l *TemporalLogger) Error(msg string, keyvals ...interface{}) {
	l.logger.Error(msg, keyvals)
}

func GetTemporalLogger(helper *log.Helper) tlog.Logger {
	return &TemporalLogger{logger: helper}
}

func GetTemporalClientOptions(config *config.Config) client.Options {
	f := config.GetWorkflow()
	opt := client.Options{}
	if f == nil {
		return opt
	}
	if f.HostPort != "" {
		opt.HostPort = f.HostPort
	}
	if f.Namespace != "" {
		opt.Namespace = f.Namespace
	}
	if f.Identity != "" {
		opt.Identity = f.Identity
	}
	if f.DisableErrorCodeMetricTags {
		opt.DisableErrorCodeMetricTags = f.DisableErrorCodeMetricTags
	}
	return opt
}

func GetTemporalWorkerOptions(workerName string, config *config.Config) worker.Options {
	opt := worker.Options{}
	f := config.GetWorkflow()
	if f == nil {
		return opt
	}
	w, ok := f.Workers[workerName]
	if !ok || w == nil {
		return opt
	}
	if w.MaxConcurrentActivityExecutionSize != 0 {
		opt.MaxConcurrentActivityExecutionSize = int(w.MaxConcurrentActivityExecutionSize)
	}
	if w.WorkerActivitiesPerSecond != 0 {
		opt.WorkerActivitiesPerSecond = float64(w.WorkerActivitiesPerSecond)
	}
	if w.MaxConcurrentLocalActivityExecutionSize != 0 {
		opt.MaxConcurrentLocalActivityExecutionSize = int(w.MaxConcurrentLocalActivityExecutionSize)
	}
	if w.WorkerLocalActivitiesPerSecond != 0 {
		opt.WorkerLocalActivitiesPerSecond = float64(w.WorkerLocalActivitiesPerSecond)
	}
	if w.TaskQueueActivitiesPerSecond != 0 {
		opt.TaskQueueActivitiesPerSecond = float64(w.TaskQueueActivitiesPerSecond)
	}
	if w.MaxConcurrentActivityTaskPollers != 0 {
		opt.MaxConcurrentActivityTaskPollers = int(w.MaxConcurrentActivityTaskPollers)
	}
	if w.MaxConcurrentWorkflowTaskExecutionSize != 0 {
		opt.MaxConcurrentWorkflowTaskExecutionSize = int(w.MaxConcurrentWorkflowTaskExecutionSize)
	}
	if w.MaxConcurrentWorkflowTaskPollers != 0 {
		opt.MaxConcurrentWorkflowTaskPollers = int(w.MaxConcurrentWorkflowTaskPollers)
	}
	if w.EnableLoggingInReplay {
		opt.EnableLoggingInReplay = w.EnableLoggingInReplay
	}
	// 先转为 int64 纳秒时长再乘毫秒，int32 的全部正值均可表示，0 保留 SDK 默认值。
	opt.StickyScheduleToStartTimeout = time.Duration(w.StickyScheduleToStartTimeout) * time.Millisecond
	opt.WorkerStopTimeout = time.Duration(w.WorkerStopTimeout) * time.Millisecond
	if w.EnableSessionWorker {
		opt.EnableSessionWorker = w.EnableSessionWorker
	}
	if w.MaxConcurrentSessionExecutionSize != 0 {
		opt.MaxConcurrentSessionExecutionSize = int(w.MaxConcurrentSessionExecutionSize)
	}
	if w.DisableWorkflowWorker {
		opt.DisableWorkflowWorker = w.DisableWorkflowWorker
	}
	if w.LocalActivityWorkerOnly {
		opt.LocalActivityWorkerOnly = w.LocalActivityWorkerOnly
	}
	if w.Identity != "" {
		opt.Identity = w.Identity
	}
	opt.DeadlockDetectionTimeout = time.Duration(w.DeadlockDetectionTimeout) * time.Millisecond
	opt.MaxHeartbeatThrottleInterval = time.Duration(w.MaxHeartbeatThrottleInterval) * time.Millisecond
	opt.DefaultHeartbeatThrottleInterval = time.Duration(w.DefaultHeartbeatThrottleInterval) * time.Millisecond
	if w.DisableEagerActivities {
		opt.DisableEagerActivities = w.DisableEagerActivities
	}
	if w.MaxConcurrentEagerActivityExecutionSize != 0 {
		opt.MaxConcurrentEagerActivityExecutionSize = int(w.MaxConcurrentEagerActivityExecutionSize)
	}
	if w.DisableRegistrationAliasing {
		opt.DisableRegistrationAliasing = w.DisableRegistrationAliasing
	}
	if w.BuildId != "" || w.UseBuildIdForVersioning {
		// 工作队列名标识部署，构建 ID 仅在相同部署内区分版本。
		opt.DeploymentOptions = worker.DeploymentOptions{UseVersioning: w.UseBuildIdForVersioning, Version: worker.WorkerDeploymentVersion{DeploymentName: workerName, BuildID: w.BuildId}}
	}
	return opt
}
