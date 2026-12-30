package entkit

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// SearchBounds 校验按相关性、唯一键排序的搜索请求。首屏没有游标，续页必须携带完整的排序值对。
// 授权与筛选仍由每次请求重新确定，游标只决定从何处继续。
func SearchBounds(size *int32, maximum int32, after []string) (int, error) {
	limit, err := ReadSize(size, maximum)
	if err != nil || len(after) == 0 {
		return limit, err
	}
	if len(after) != 2 || strings.TrimSpace(after[1]) == "" {
		return 0, errors.New("搜索游标缺少排序值或唯一键")
	}
	score, err := strconv.ParseFloat(after[0], 64)
	if err != nil || math.IsInf(score, 0) || math.IsNaN(score) {
		return 0, errors.New("搜索游标的相关性无效")
	}
	return limit, nil
}
