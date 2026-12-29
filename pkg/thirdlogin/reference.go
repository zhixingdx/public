package thirdlogin

import (
	"github.com/google/uuid"
	"strings"
)

// ValidateReference 用于目录 Ent 入库边界。无密钥的同步来源及独立微信小程序可以没有引用。
func ValidateReference(ref string) error {
	if ref == "" {
		return nil
	}
	raw, ok := strings.CutPrefix(ref, "fed1.")
	id, err := uuid.Parse(raw)
	if !ok || err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 || id.String() != raw {
		return ErrProvider
	}
	return nil
}
