package entkit

import (
	"context"

	"github.com/samber/lo"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
)

// SetIfPresent 对已提供的标量赋值，包括显式的零值。清空、加密和集合替换由各字段的专用代码处理。
func SetIfPresent[T, B any](value *T, set func(T) B) {
	if value != nil {
		set(*value)
	}
}

// WhereValue 仅在提供了筛选值时追加条件。
func WhereValue[P, T any](where []P, value *T, match func(T) P) []P {
	if value != nil {
		return append(where, match(*value))
	}
	return where
}

// WhereIn 用于可选的集合筛选。写操作的主键范围始终由仓储单独校验。
func WhereIn[P, T any](where []P, values []T, match func(...T) P) []P {
	if len(values) != 0 {
		return append(where, match(values...))
	}
	return where
}

// RequiredIDs 在读取或修改指定记录时拒绝空范围，避免退化为全租户操作。
func RequiredIDs[P any](ctx context.Context, l *lang.CommonLang, ids []string, eq func(string) P, in func(...string) P) (P, error) {
	ids = lo.Compact(ids)
	switch len(ids) {
	case 0:
		var zero P
		return zero, fault.ErrorBadRequest("%s", l.GetParamCanNotEmptyMsg(ctx, "idIn"))
	case 1:
		return eq(ids[0]), nil
	default:
		return in(ids...), nil
	}
}
