package agentcontract

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// 操作声明与校验摘要分别由受控的部署文件和发布配置提供。进程生命周期内固定同一快照。
// 新版本通过重新发布切换，运行中的请求不会在校验和派发之间读到不同配置。
var deployment = sync.OnceValues(func() (*Catalog, error) {
	return loadDeployment(os.Getenv("PIVOT_AGENT_CATALOG_FILE"), os.Getenv("PIVOT_AGENT_CATALOG_DIGEST"))
})

// loadDeployment 加载部署指定的目录并保留配置校验错误。
func loadDeployment(path, digest string) (*Catalog, error) {
	if path == "" && digest == "" {
		return Compile(Config{})
	}
	if !filepath.IsAbs(path) || !hashPattern.MatchString(digest) {
		return nil, errors.New("须同时配置操作目录绝对路径和发布摘要")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("无法读取操作目录")
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > maxConfigBytes {
		return nil, errors.New("操作目录文件无效或过大")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, errors.New("读取操作目录失败")
	}
	c, err := CompileJSON(raw)
	if err != nil {
		return nil, err
	}
	if c.Digest() != digest {
		return nil, errors.New("操作目录与独立发布摘要不一致")
	}
	return c, nil
}

// ValidateDeployment 在服务启动时阻止不完整或过期的目录进入运行态。
func ValidateDeployment() error { _, err := deployment(); return err }

// Active 与启动校验读取同一目录。加载失败时所有查询均返回未授权。
func Active() *Catalog {
	c, err := deployment()
	if err != nil {
		return nil
	}
	snapshot := *c
	return &snapshot
}

// ModelOperation 核验受托用途与模型入口。仅允许来源明确声明的业务版本。
// 模型侧用途与绑定用途可以不同，同一来源、版本的模型用途必须唯一。
func (c *Catalog) ModelOperation(source, action, version string) (Entry, bool) {
	if c == nil || source == "" || action == "" || version == "" {
		return Entry{}, false
	}
	key, ok := c.byModel[[3]string{source, action, version}]
	if !ok {
		return Entry{}, false
	}
	e := c.entries[key]
	if e.Disabled || e.Mode == ModeTrial {
		return Entry{}, false
	}
	return e.clone(), true
}

// HasSource 包括已停用的工作负载，防止停用后以普通服务身份绕过查验。
func (c *Catalog) HasSource(source string) bool { return c != nil && c.sources[source] }

// AllowsTaskSource 限制可用服务主体记账的受托业务。
func (c *Catalog) AllowsTaskSource(source string) bool { return c != nil && c.taskSources[source] }
