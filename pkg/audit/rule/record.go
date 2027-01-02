package rule

import "encoding/json"

// 正文按领域 JSON 计量。信封和批量还要分别校验原始请求与规范化证据。
// 只有源库的完整存储投影可以使用归档预算，不扩大中央接收上限。
const (
	DetailBytes   = 8 << 10
	BodyBytes     = 64 << 10
	EnvelopeBytes = 96 << 10
	BatchBytes    = 2 << 20
	ArchiveBytes  = 16 << 20
	MaxChanges    = 200
	MaxRecords    = 100
)

// Change 保留JSON文本及presence，避免缺失与null混淆。
type Change struct {
	Path          string  `json:"path"`
	BeforePresent bool    `json:"beforePresent"`
	Before        *string `json:"-"`
	AfterPresent  bool    `json:"afterPresent"`
	After         *string `json:"-"`
}

// ValidPresence 不允许缺失的值冒充 JSON null，也不接受两端均缺失的变更。
func (c Change) ValidPresence() bool {
	return (c.BeforePresent || c.AfterPresent) && c.BeforePresent == (c.Before != nil) && c.AfterPresent == (c.After != nil)
}

// MarshalJSON 将内容编码成真正JSON值，摘要不依赖文本空白与对象键顺序。
func (c Change) MarshalJSON() ([]byte, error) {
	m := map[string]any{"path": c.Path, "beforePresent": c.BeforePresent, "afterPresent": c.AfterPresent}
	if c.Before != nil {
		m["before"] = json.RawMessage(*c.Before)
	}
	if c.After != nil {
		m["after"] = json.RawMessage(*c.After)
	}
	return json.Marshal(m)
}

// UnmarshalJSON 从保存的规范正文恢复presence和原始数值表示。
func (c *Change) UnmarshalJSON(raw []byte) error {
	var v struct {
		Path          string          `json:"path"`
		BeforePresent bool            `json:"beforePresent"`
		Before        json.RawMessage `json:"before"`
		AfterPresent  bool            `json:"afterPresent"`
		After         json.RawMessage `json:"after"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	c.Path = v.Path
	c.BeforePresent = v.BeforePresent
	c.AfterPresent = v.AfterPresent
	c.Before = nil
	c.After = nil
	if len(v.Before) > 0 {
		s := string(v.Before)
		c.Before = &s
	}
	if len(v.After) > 0 {
		s := string(v.After)
		c.After = &s
	}
	return nil
}
