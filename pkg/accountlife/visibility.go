// Package accountlife 为三个账号目录提供回收记录的默认隔离和处置回执。
package accountlife

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"

	"entgo.io/ent"
	"entgo.io/ent/dialect/sql"
)

type includeRecycled struct{}

// WithRecycled 仅用于已授权的回收处置，以及防止重复注册或换绑的标识占用核验。
// 处置必须按租户、账号和本次回收号限定目标。占用核验不能据此登录或返回回收账号资料。
// 私有键只在当前进程生效，不接受客户端标志或跨服务元数据。
func WithRecycled(ctx context.Context) context.Context {
	return context.WithValue(ctx, includeRecycled{}, true)
}

// Visibility 在 Ent 遍历前附加当前目录的普通可见性条件，详情、列表、计数和关联预加载使用同一规则。
func Visibility[Q any](scope func(Q)) ent.TraverseFunc {
	return func(ctx context.Context, raw ent.Query) error {
		q, ok := raw.(Q)
		if !ok || scope == nil {
			return errors.New("账号回收查询与目录类型不匹配")
		}
		if ctx.Value(includeRecycled{}) != true {
			scope(q)
		}
		return nil
	}
}

// Guard 在实际更新与删除语句中约束回收号，避免预检结束后误写刚被回收的账号。
// 专用处置事务显式携带回收号，由目录在同一事务中锁定和核对。
func Guard(column string) ent.Hook {
	return func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if m.Op().Is(ent.OpUpdate|ent.OpUpdateOne|ent.OpDelete|ent.OpDeleteOne) && ctx.Value(includeRecycled{}) != true {
				scoped, ok := m.(interface{ WhereP(...func(*sql.Selector)) })
				if !ok || column == "" {
					return nil, errors.New("账号写入缺少回收范围限定")
				}
				scoped.WhereP(sql.FieldEQ(column, ""))
			}
			return next.Mutate(ctx, m)
		})
	}
}

// Disposition 将操作人与具体回收单、处置动作和用途一同绑定，仅存摘要。
// 逐项写入长度，避免可变长度字段或用途中的分隔符改变命令边界。
func Disposition(tenantID, accountID, recycleID, action, purpose, staffID string) string {
	buf := []byte("pivot.account.disposition.v1")
	for _, value := range [...]string{tenantID, accountID, recycleID, action, purpose, staffID} {
		buf = binary.BigEndian.AppendUint64(buf, uint64(len(value)))
		buf = append(buf, value...)
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}
