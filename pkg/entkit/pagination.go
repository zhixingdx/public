// Package entkit 为生成代码和手写适配器提供与具体资源、协议无关的查询边界。
package entkit

import (
	"errors"
	"math"
)

// DefaultQueryMax 是表未另行限制时 QueryRows 的最大返回条数。
const DefaultQueryMax = 1000

// ReadSize 校验 QueryRows 的 limit 或 List、Search 的 pageSize。
// 调用方按方法传入上限。未指定时取 20 与上限中的小值，显式越界不能静默截断。
func ReadSize(requested *int32, maximum int32) (int, error) {
	if maximum <= 0 {
		return 0, errors.New("必须配置正数查询上限")
	}
	if requested == nil {
		return int(min(20, maximum)), nil
	}
	if *requested < 1 || *requested > maximum {
		return 0, errors.New("查询条数超出允许范围")
	}
	return int(*requested), nil
}

// PageBounds 只供 List 使用。QueryRows 不接受偏移，Search 通过搜索引擎的排序游标续读。
func PageBounds(page, size *int32, maximum int32) (offset, limit int, err error) {
	limit, err = ReadSize(size, maximum)
	if err != nil {
		return 0, 0, err
	}
	if page == nil {
		return 0, limit, nil
	}
	// Ent 的 Offset 参数是 int，先判断乘积是否可表示，避免分页绕回首页。
	if *page < 1 || int(*page-1) > math.MaxInt/limit {
		return 0, 0, errors.New("页码超出允许范围")
	}
	return int(*page-1) * limit, limit, nil
}

// TotalPages 根据 List 在同一授权范围内的计数向上取整，不把 64 位总数转成浮点数。
func TotalPages(count int64, size int) (int32, error) {
	if count < 0 || size <= 0 {
		return 0, errors.New("总数或每页条数无效")
	}
	if count == 0 {
		return 0, nil
	}
	pages := 1 + (count-1)/int64(size)
	if pages > math.MaxInt32 {
		return 0, errors.New("总页数超出协议范围")
	}
	return int32(pages), nil
}
