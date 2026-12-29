package entkit

import "context"

// GuardedWrite 仅写入守卫核验和补全后的对象。
func GuardedWrite[T any](ctx context.Context, tenant string, row *T,
	before, write func(context.Context, string, *T) (*T, error),
) (*T, error) {
	checked, err := before(ctx, tenant, row)
	if err != nil {
		return nil, err
	}
	return write(ctx, tenant, checked)
}

// GuardedBatch 将守卫返回的标识集合交给同一租户的批量写入方法。
func GuardedBatch[ID any](ctx context.Context, tenant string, ids []ID,
	before func(context.Context, string, ...ID) ([]ID, error),
	write func(context.Context, string, ...ID) (int, error),
) (int, error) {
	checked, err := before(ctx, tenant, ids...)
	if err != nil {
		return 0, err
	}
	return write(ctx, tenant, checked...)
}
