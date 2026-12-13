package fieldrule

import (
	"errors"
	"math"
)

// Finite 阻止 NaN 绕过上下界比较，同时拒绝无穷值。
func Finite(value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return errors.New("数值必须是有限值")
	}
	return nil
}
