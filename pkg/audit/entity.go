package audit

import (
	"database/sql/driver"
	"encoding/json"
)

// EntityProjection 只接收生成器逐项列出的新建字段。任一项失败后停止编码，禁止提交部分投影。
type EntityProjection struct {
	values Values
	err    error
}

func (p *EntityProjection) Add(name, kind string, value any) {
	if p.err != nil {
		return
	}
	raw, err := EntityValue(kind, value)
	p.put(name, raw, err)
}

// AddScannedJSON 用 Ent 的实际字段编码器冻结 JSON，和从数据库回读的表示一致。
func AddScannedJSON[T any](p *EntityProjection, name string, value T, encode func(T) (driver.Value, error)) {
	if p.err != nil {
		return
	}
	stored, err := encode(value)
	if err != nil {
		p.err = err
		return
	}
	raw, err := SQLValue("json", stored)
	p.put(name, raw, err)
}

func (p *EntityProjection) put(name string, raw json.RawMessage, err error) {
	p.err = err
	if err == nil && raw != nil {
		if p.values == nil {
			p.values = Values{}
		}
		p.values[name] = raw
	}
}

func (p *EntityProjection) Values() (Values, error) {
	if p.err != nil {
		return nil, p.err
	}
	if p.values == nil {
		return Values{}, nil
	}
	return p.values, nil
}

// RestoreField 将已获准恢复的字段解码到实体，并调用同类型的 Ent setter。
// 可选或有默认值的字段缺失时保留数据库默认行为，其余普通字段沿用模型零值。
func RestoreField[T, Builder any](raw json.RawMessage, dst *T, set func(T) Builder, required bool) error {
	if len(raw) != 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, dst); err != nil {
			return err
		}
	} else if !required {
		return nil
	}
	set(*dst)
	return nil
}
