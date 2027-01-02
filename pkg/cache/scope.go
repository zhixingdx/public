package cache

import (
	"errors"
	"strings"
)

// ValidTenantScope 在访问缓存和回源前拒绝空租户，空集合不能通过行校验弥补缺失的范围。
func ValidTenantScope(tenantID string) bool {
	return strings.TrimSpace(tenantID) != ""
}

// ErrInvalidScope 不携带租户、缓存键或原始数据。
var ErrInvalidScope = errors.New("缓存数据不符合租户或状态范围")

// Scope 由生成器依据回源谓词提供，复用各表对敏感字段的序列化规则。
type Scope[T any] func(*T) bool

func (s Scope[T]) Check(rows ...*T) error {
	for _, row := range rows {
		if row == nil || s == nil || !s(row) {
			return ErrInvalidScope
		}
	}
	return nil
}

func (s Scope[T]) EncodeRow(row *T, encode func(*T) ([]byte, error)) ([]byte, error) {
	if err := s.Check(row); err != nil {
		return nil, err
	}
	return encode(row)
}

func (s Scope[T]) EncodeRows(rows []*T, encode func([]*T) ([]byte, error)) ([]byte, error) {
	if err := s.Check(rows...); err != nil {
		return nil, err
	}
	return encode(rows)
}

func (s Scope[T]) DecodeRow(data []byte, decode func([]byte) (*T, error)) (*T, error) {
	row, err := decode(data)
	if err != nil {
		return nil, err
	}
	if err = s.Check(row); err != nil {
		return nil, err
	}
	return row, nil
}

func (s Scope[T]) DecodeRows(data []byte, decode func([]byte) ([]*T, error)) ([]*T, error) {
	rows, err := decode(data)
	if err != nil {
		return nil, err
	}
	if err = s.Check(rows...); err != nil {
		return nil, err
	}
	return rows, nil
}
