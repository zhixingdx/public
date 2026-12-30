package fieldrule

import (
	"errors"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// MaxUnitIDBytes 与 Tenant 表的主键保持一致，保留 Ent 对列长和入参的双重约束。
const MaxUnitIDBytes = meta.MaxUnitIDBytes

// UnitID 校验对真实单位的引用，不能把系统域作为经办、申请或收件单位。
func UnitID(id string) error {
	if !meta.ValidUnitID(id) {
		return errors.New("单位 ID 格式无效")
	}
	return nil
}

// OptionalUnitID 允许登记前尚未分配目标单位，已分配的值遵守相同边界。
func OptionalUnitID(id string) error {
	if id == "" {
		return nil
	}
	return UnitID(id)
}
