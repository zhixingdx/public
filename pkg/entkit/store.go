package entkit

import (
	"context"

	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
)

// Store 复用查询、写入和投影的固定步骤。租户、可见范围、字段及审计条件由各表的构建器指定。
type Store[Row, Model any] struct {
	// 仅需要批量预签名等专用处理的表提供 ProjectAll。
	ProjectAll func(context.Context, []*Row) []*Model
	Project    func(context.Context, *Row) *Model
	Handle     func(context.Context, error) error
	Invalidate func(context.Context, string, ...*Row) error
	Log        *log.Helper
}

func (s Store[R, M]) Only(ctx context.Context, load func(context.Context) (*R, error)) (*M, error) {
	row, err := load(ctx)
	if err != nil {
		return nil, s.Handle(ctx, err)
	}
	return s.Project(ctx, row), nil
}

func (s Store[R, M]) All(ctx context.Context, load func(context.Context) ([]*R, error)) ([]*M, error) {
	rows, err := load(ctx)
	if err != nil {
		return nil, s.Handle(ctx, err)
	}
	if s.ProjectAll != nil {
		return s.ProjectAll(ctx, rows), nil
	}
	return MapRows(ctx, rows, s.Project), nil
}

// Save 编辑时同时失效旧行和新行关联的缓存，新增时仅失效新行。
func (s Store[R, M]) Save(ctx context.Context, tenant string, save func(context.Context) (*R, error), previous ...*R) (*M, error) {
	row, err := save(ctx)
	if err != nil {
		return nil, s.Handle(ctx, err)
	}
	if s.Invalidate != nil {
		s.invalidate(ctx, tenant, append(previous, row)...)
	}
	return s.Project(ctx, row), nil
}

// UpdateMatching 限定在预查命中的主键内更新。调用端还需在写入时复核原租户和状态条件。
func (s Store[R, M]) UpdateMatching(ctx context.Context, tenant string, load func(context.Context) ([]*R, error),
	id func(*R) string, update func([]string) (int, error),
) (int, error) {
	rows, err := load(ctx)
	if err != nil {
		return 0, s.Handle(ctx, err)
	}
	if len(rows) == 0 {
		return 0, nil
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = id(row)
	}
	n, err := update(ids)
	if err != nil {
		return 0, s.Handle(ctx, err)
	}
	// 单行竞争落空无需失效；批量写无法逐行判断结果，沿用整批失效策略。
	if s.Invalidate != nil && (n > 0 || len(rows) > 1) {
		s.invalidate(ctx, tenant, rows...)
	}
	return n, nil
}

func (s Store[R, M]) invalidate(ctx context.Context, tenant string, rows ...*R) {
	if err := s.Invalidate(ctx, tenant, rows...); err != nil {
		s.Log.WithContext(ctx).Errorw("fn", "cacheInvalidationAfterMutation", "msg", "数据库写入已提交但缓存失效失败", "error", err)
	}
}
