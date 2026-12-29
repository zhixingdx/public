package agentcontract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Config 是发布时的完整操作集，禁止同名覆盖。
// ExpectedDigest 由发布方独立提供时，检查最终目录和停用状态。
type Config struct {
	Executor       string        `json:"executor,omitempty" yaml:"executor,omitempty"`
	Declarations   []Declaration `json:"declarations" yaml:"declarations"`
	Disabled       []string      `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	ExpectedDigest string        `json:"expectedDigest,omitempty" yaml:"expectedDigest,omitempty"`
}

// Declaration 指定已审批的工作负载。执行时必须由证书和可信委托核实 Source。
type Declaration struct {
	Source    string     `json:"source" yaml:"source"`
	Actions   []Action   `json:"actions" yaml:"actions"`
	Templates []Template `json:"templates" yaml:"templates"`
}

// Template 是来源内的静态文案。每条模板必须有明文和独立摘要。
// 只接受整段文字，不解释模板语言、表达式或外部资源。
type Template struct {
	Name    string `json:"name" yaml:"name"`
	Version string `json:"version" yaml:"version"`
	Text    string `json:"text,omitempty" yaml:"text,omitempty"`
	Digest  string `json:"digest" yaml:"digest"`
}

type Labels struct {
	ZhCN   string `json:"zh-CN" yaml:"zh-CN"`
	ZhHant string `json:"zh-Hant" yaml:"zh-Hant"`
	EnUS   string `json:"en-US" yaml:"en-US"`
	Ru     string `json:"ru" yaml:"ru"`
}

// Definition 的 Material 与 Result 是版本化的格式标识，不能携带动态 Schema。
// ModelAction 允许受托执行与模型记录使用不同的操作标识，两者均需唯一。
type Definition struct {
	Shareable bool `json:"shareable,omitempty" yaml:"shareable,omitempty"`
	Route     bool `json:"route,omitempty" yaml:"route,omitempty"`

	Action      string   `json:"action" yaml:"action"`
	Version     string   `json:"version" yaml:"version"`
	Profile     string   `json:"profile" yaml:"profile"`
	ModelAction string   `json:"modelAction,omitempty" yaml:"modelAction,omitempty"`
	Audience    []string `json:"audience" yaml:"audience"`
	Material    string   `json:"material" yaml:"material"`
	Result      string   `json:"result" yaml:"result"`
	Template    string   `json:"template" yaml:"template"`
	Quality     string   `json:"quality" yaml:"quality"`
	Paths       []string `json:"paths" yaml:"paths"`
	Tools       []string `json:"tools,omitempty" yaml:"tools,omitempty"`
	Stages      []Stage  `json:"stages,omitempty" yaml:"stages,omitempty"`
	Display     Labels   `json:"display" yaml:"display"`
}

type Action = Definition

// Entry 是编译后副本。Digest 固定操作语义及模板，停用不会改变历史证据。
// 停用时仅可借助 Declared 核对历史，禁止发起新执行或交付内容。
type Entry struct {
	Definition
	Source         string `json:"source"`
	Mode           string `json:"mode"`
	TemplateDigest string `json:"templateDigest"`
	Digest         string `json:"digest"`
	Disabled       bool   `json:"disabled"`
}

// Key 将来源、动作和版本组合成目录中的唯一索引。
func (e Entry) Key() string { return e.Source + "/" + e.Action + "/" + e.Version }

// Supports 判断启用的声明能否服务指定受众。
func (e Entry) Supports(audience string) bool {
	return !e.Disabled && slices.Contains(e.Audience, audience)
}

// AllowsPath 只匹配已启用操作显式登记的执行路径。
func (e Entry) AllowsPath(path string) bool { return !e.Disabled && slices.Contains(e.Paths, path) }

// AllowsTool 校验工具已列入可用操作声明。
func (e Entry) AllowsTool(tool string) bool { return !e.Disabled && slices.Contains(e.Tools, tool) }

// RequiresBinding 标识需要绑定执行资源的同步或异步操作。
func (e Entry) RequiresBinding() bool { return e.Mode == ModeSync || e.Mode == ModeAsync }

// ResolveAudience 只有单一受众才允许省略。多受众请求不得回退到默认员工。
func (e Entry) ResolveAudience(requested string) string {
	if requested == "" && len(e.Audience) == 1 {
		requested = e.Audience[0]
	}
	if e.Supports(requested) {
		return requested
	}
	return ""
}

// DeclaredActor 只用于核实已受理原单中的执行主体。停用后仍可核账，不能据此派发或交付内容。
func (e Entry) DeclaredActor(actor string) bool {
	if e.Quality == "binding_proof_v1" {
		if len(e.Audience) != 1 || actor != "staff" && actor != "member" {
			return false
		}
		// 只有来源定义的业务受众可由两类账号办理，具名账号域不能互相替代。
		switch e.Audience[0] {
		case "staff", "member":
			return e.Audience[0] == actor
		default:
			return e.Audience[0] != "" && e.Audience[0] != "service"
		}
	}
	return slices.Contains(e.Audience, actor)
}

// AcceptsActor 同时检查启用状态、指定受众与当前执行主体的组合，不授予业务资格。
func (e Entry) AcceptsActor(audience, actor string) bool {
	return e.Supports(audience) && e.DeclaredActor(actor) && (e.Quality == "binding_proof_v1" || actor == audience)
}

// clone 复制可变成员，避免调用方修改共享目录。
func (e Entry) clone() Entry {
	e.Audience = slices.Clone(e.Audience)
	e.Paths = slices.Clone(e.Paths)
	e.Tools = slices.Clone(e.Tools)
	e.Stages = slices.Clone(e.Stages)
	for i := range e.Stages {
		e.Stages[i].Inputs = slices.Clone(e.Stages[i].Inputs)
	}
	return e
}

// Executor 返回发布方允许代理执行的精确工作负载，未配置时不启用代理。
func (c *Catalog) Executor() string {
	if c == nil {
		return ""
	}
	return c.executor
}

type Catalog struct {
	executor                                string
	sources, taskSources, suggestionSources map[string]bool
	entries                                 map[string]Entry
	byResult                                map[string]string
	byModel                                 map[[3]string]string
	text                                    map[string]string
	keys                                    []string
	digest                                  string
}

// Digest 提供当前目录的稳定摘要以核对部署一致性。
func (c *Catalog) Digest() string {
	if c == nil {
		return ""
	}
	return c.digest
}

// Declared 逐项核对键，禁止用斜杠或子身份拼接已登记的来源。
func (c *Catalog) Declared(source, action, version string) (Entry, bool) {
	if c == nil || len(source) > 63 || len(action) > 63 || len(version) > 8 {
		return Entry{}, false
	}
	e, ok := c.entries[source+"/"+action+"/"+version]
	if !ok || e.Source != source || e.Action != action || e.Version != version {
		return Entry{}, false
	}
	return e.clone(), true
}

// Lookup 按来源、动作与版本定位可执行的声明。
func (c *Catalog) Lookup(source, action, version string) (Entry, bool) {
	e, ok := c.Declared(source, action, version)
	if !ok || e.Disabled {
		return Entry{}, false
	}
	return e, true
}

// Operations 只列出启用的声明，按键排序。对外展示前仍需按租户与身份筛选。
func (c *Catalog) Operations() []Entry {
	return c.operations(false)
}

// DeclaredOperations 供静态准入配置校验和原单回执核对使用，包含停用项。不能作为新派发依据。
func (c *Catalog) DeclaredOperations() []Entry {
	return c.operations(true)
}

// operations 按是否包含停用项筛选并整理目录条目。
func (c *Catalog) operations(includeDisabled bool) []Entry {
	if c == nil {
		return nil
	}
	out := make([]Entry, 0, len(c.keys))
	for _, key := range c.keys {
		if e := c.entries[key]; includeDisabled || !e.Disabled {
			out = append(out, e.clone())
		}
	}
	return out
}

// TemplateText 只返回启用的静态文字。
func (c *Catalog) TemplateText(source, action, version string) (string, bool) {
	e, ok := c.Lookup(source, action, version)
	if !ok {
		return "", false
	}
	text := c.text[e.Key()]
	return text, text != ""
}

// TemplateChecksum 供声明制品构建时计算。文本、名称和版本都参与，不做空白折叠。
func TemplateChecksum(name, version, text string) string {
	return checksum([]byte("agent-template/v1\n" + name + "\n" + version + "\n" + text))
}

// checksum 对规范化的目录内容计算稳定摘要。
func checksum(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Compile 全量校验后一次性返回目录，不对旧目录做原地修改，也不发布部分成功的声明。
func Compile(cfg Config) (*Catalog, error) {
	if len(cfg.Declarations) > maxSources || len(cfg.Disabled) > maxActions {
		return nil, errors.New("操作目录配置或规模不合法")
	}
	c := &Catalog{suggestionSources: make(map[string]bool), byResult: make(map[string]string), taskSources: make(map[string]bool), byModel: make(map[[3]string]string), entries: make(map[string]Entry), text: make(map[string]string)}
	if cfg.Executor != "" && (len(cfg.Executor) > 63 || !workload.MatchString(cfg.Executor)) {
		return nil, errors.New("无效的代理工作负载")
	}
	c.executor = cfg.Executor
	sources := make(map[string]bool)
	for i, d := range cfg.Declarations {
		if len(d.Source) > 63 || !workload.MatchString(d.Source) || sources[d.Source] || d.Source == cfg.Executor || strings.HasPrefix(d.Source, "base-") {
			return nil, fmt.Errorf("第 %d 项来源无效或重复", i+1)
		}
		sources[d.Source] = true
		if err := c.add(d); err != nil {
			return nil, fmt.Errorf("来源 %s 声明无效 %w", d.Source, err)
		}
	}
	c.sources = sources
	for _, key := range cfg.Disabled {
		e, ok := c.entries[key]
		if !ok || e.Disabled {
			return nil, errors.New("停用项未登记或重复")
		}
		e.Disabled = true
		c.entries[key] = e
	}
	// 中间输出只能属于一个操作，不能作为另一个用途的终稿或步骤类型。
	schemas := map[string]bool{}
	for _, e := range c.entries {
		if len(e.Stages) == 0 {
			continue
		}
		schema := e.Stages[1].Schema
		if schemas[schema] || c.byResult[schema] != "" {
			return nil, errors.New("中间输出与已登记的契约冲突")
		}
		schemas[schema] = true
	}
	slices.Sort(c.keys)
	manifest := []string{"agent-catalog/v2", c.executor}
	for _, key := range c.keys {
		e := c.entries[key]
		if e.Profile == ProfileSuggestion {
			c.suggestionSources[e.Source] = true
		}
		if !e.Disabled && e.Mode == ModeAsync && e.Supports("service") {
			c.taskSources[e.Source] = true
		}
		marker := "+"
		if e.Disabled {
			marker = "-"
		}
		manifest = append(manifest, marker+e.Digest)
	}
	c.digest = checksum([]byte(strings.Join(manifest, "\n")))
	if cfg.ExpectedDigest != "" && cfg.ExpectedDigest != c.digest {
		return nil, errors.New("操作目录与发布摘要不一致")
	}
	return c, nil
}

// add 检查声明冲突并将条目写入目录索引。
func (c *Catalog) add(d Declaration) error {
	if len(d.Actions) < 1 || len(d.Actions) > maxPerSource || len(c.entries)+len(d.Actions) > maxActions || len(d.Templates) < 1 || len(d.Templates) > len(d.Actions) {
		return errors.New("操作或模板数量不合法")
	}
	templates := make(map[string]Template)
	for i, t := range d.Templates {
		if !t.valid() {
			return fmt.Errorf("模板 %d 无效或摘要不符", i+1)
		}
		key := t.Name + "/" + t.Version
		if templates[key].Name != "" {
			return fmt.Errorf("模板 %d 重复", i+1)
		}
		templates[key] = t
	}
	used := make(map[string]bool)
	for i, action := range d.Actions {
		if len(action.Audience) > 2 || len(action.Paths) > 2 || len(action.Tools) > 1 || len(action.Stages) > 5 {
			return fmt.Errorf("操作 %d 超出受众、路径或工具上限", i+1)
		}
		t, ok := templates[action.Template]
		if !ok {
			return fmt.Errorf("操作 %d 缺少固定模板", i+1)
		}
		used[action.Template] = true
		e := Entry{Definition: action, Source: d.Source, TemplateDigest: t.Digest}.clone()
		if !e.validate() {
			return fmt.Errorf("操作 %d 与技术档位或声明约束不符", i+1)
		}
		key := e.Key()
		if _, exists := c.entries[key]; exists {
			return errors.New("同名操作和版本重复")
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		e.Digest = checksum(append([]byte("agent-operation/v1\n"), raw...))
		k := [3]string{e.Source, e.ModelAction, e.Version}
		if c.byModel[k] != "" {
			return errors.New("同一工作负载的模型用途和版本必须唯一")
		}
		// 独立评测按契约和受众存证，同一结果标识不得跨操作或跨版本复用。
		if c.byResult[e.Result] != "" || e.Result == "grounded-v1" {
			return errors.New("结果契约与已登记的契约冲突")
		}
		c.byResult[e.Result] = key
		c.byModel[k] = key
		c.entries[key] = e
		c.keys = append(c.keys, key)
		if t.Text != "" {
			c.text[key] = t.Text
		}
	}
	if len(used) != len(templates) {
		return errors.New("声明存在未引用模板")
	}
	return nil
}

// HasSuggestion 判断是否登记了建议用途，包含已停用操作的查单。发起执行还须核对当前启用状态。
func (c *Catalog) HasSuggestion(source string) bool {
	return c != nil && c.suggestionSources[source]
}
