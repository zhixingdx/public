package entkit

import "context"

// MapRows 保留每行的位置，逐行投影时沿用调用上下文。空输入始终返回非 nil 空切片。
func MapRows[Row, Model any](ctx context.Context, rows []*Row, view func(context.Context, *Row) *Model) []*Model {
	models := make([]*Model, len(rows))
	for i, row := range rows {
		models[i] = view(ctx, row)
	}
	return models
}
