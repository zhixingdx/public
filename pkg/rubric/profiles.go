// Package rubric 核验结构化打分的数值、证据和匿名样本。业务原单、模板和采纳决定由来源维护。
package rubric

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
)

const (
	Units          = "score_units_v1"
	Decimal        = "score_decimal_v1"
	MaxInputBytes  = 128 << 10
	MaxOutputBytes = 64 << 10
)

// IsProfile 识别受支持的离散或小数评分配置。
func IsProfile(profile string) bool { return profile == Units || profile == Decimal }

// Supports 按受众限制评分配置可用范围。
func Supports(profile, audience string) bool {
	return profile == Units && audience == "service" || profile == Decimal && audience == "staff"
}

var digest = regexp.MustCompile("^[a-f0-9]{64}$")

// Digest 固定计算协议原文字节摘要，幂等重试禁止重新编码。
func Digest(data []byte) string { d := sha256.Sum256(data); return hex.EncodeToString(d[:]) }

// ValidDigest 检查内容摘要是否符合约定表示。
func ValidDigest(v string) bool { return digest.MatchString(v) }

type Row struct {
	Key         string
	Max         int64
	Levels      []int64
	Description string
	Min         int64
	Whole       bool
}

// Allows 核对某一评分项可接受的计分单位。
func (r Row) Allows(units int64) bool {
	return r.Max > 0 && units >= r.Min && units <= r.Max && (!r.Whole || units%100 == 0) && (len(r.Levels) == 0 || slices.Contains(r.Levels, units))
}

type Score struct {
	Key   string `json:"key"`
	Units int64  `json:"units"`
}
