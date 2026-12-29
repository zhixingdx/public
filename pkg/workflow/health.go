package workflow

import (
	"context"
	"time"

	wf "go.temporal.io/sdk/workflow"
)

// ExecuteHealth 复用健康检查的执行与超时策略。Temporal 按函数名注册，入口仍由具体类型的 Health 方法持有。
// 泛型接收者的方法值可能被 Go 编译为 func1，无法承接已经存在的 Health 工作流。
func ExecuteHealth[T any](ctx wf.Context, activity func(context.Context) (*T, error)) (*T, error) {
	ctx = wf.WithActivityOptions(ctx, wf.ActivityOptions{StartToCloseTimeout: 5 * time.Second})
	result := new(T)
	err := wf.ExecuteActivity(ctx, activity).Get(ctx, result)
	return result, err
}
