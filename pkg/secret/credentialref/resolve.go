// Package credentialref 提供全平台统一的云原生凭据引用解析与启动配置自动展开（支持 config://、env://、file://，阻断任意路径探测与敏感路径外泄）。
package credentialref

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhixingdx/public/api/config/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

var (
	// ErrEmptyRef 表示未提供凭据引用。
	ErrEmptyRef = errors.New("凭据引用不能为空")
	// ErrNotFound 表示命名安全配置未注册或为空。
	ErrNotFound = errors.New("命名安全配置不存在")
	// ErrUnsupportedRef 表示使用了未授权或不支持的凭据引用协议。
	ErrUnsupportedRef = errors.New("不支持的凭据引用格式")
	// ErrEmptyValue 表示环境变量或挂载文件中的凭据内容为空。
	ErrEmptyValue = errors.New("安全配置内容为空")
	// ErrReadFailed 表示挂载文件凭据读取失败（刻意脱敏，不回显容器内路径）。
	ErrReadFailed = errors.New("读取文件安全配置失败")
)

// Options 控制凭据引用的信任边界与解析策略。
type Options struct {
	// Configured 对应服务部署配置 extra.credentials 映射。
	Configured map[string]string
	// AllowEmpty 允许空引用直接返回 ("", nil)，适用于可选鉴权的本地模型或处理器。
	AllowEmpty bool
	// AllowDirectSource 允许引用本身直接使用 env:// 或 file://（仅限受保护的部署配置文件或初始化种子；API 可写字段须保持 false）。
	AllowDirectSource bool
	// AllowBareKey 允许不带 config:// 前缀的裸键名在 Configured 中查找（严禁将未命中的裸字符串原样当作明文凭据返回）。
	AllowBareKey bool
}

// Resolve 按信任策略解析凭据引用；所有错误均不包含原始路径、环境变量名或凭据原文。
func Resolve(ref string, opts Options) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if opts.AllowEmpty {
			return "", nil
		}
		return "", ErrEmptyRef
	}

	if name, ok := strings.CutPrefix(ref, "config://"); ok {
		return resolveConfiguredKey(name, opts.Configured)
	}

	if IsDirectSource(ref) {
		if !opts.AllowDirectSource {
			return "", ErrUnsupportedRef
		}
		return resolveSourceTarget(ref)
	}

	if opts.AllowBareKey {
		return resolveConfiguredKey(ref, opts.Configured)
	}

	return "", ErrUnsupportedRef
}

// ValidateAPIReference 校验经由管理端/门户 API 提交的凭据引用：严禁客户端传入 file:// 或 env://，只允许引用已注册的部署命名凭据。
func ValidateAPIReference(ref string, configured map[string]string, allowBareKey, allowEmpty bool) error {
	_, err := Resolve(ref, Options{
		Configured:        configured,
		AllowEmpty:        allowEmpty,
		AllowDirectSource: false,
		AllowBareKey:      allowBareKey,
	})
	return err
}

// IsDirectSource 判断字符串是否为显式的 env:// 或 file:// 外置密钥源引用。
func IsDirectSource(val string) bool {
	trimmed := strings.TrimSpace(val)
	return strings.HasPrefix(trimmed, "env://") || strings.HasPrefix(trimmed, "file://")
}

// ExpandInlineValue 在值以 env:// 或 file:// 开头时读取对应环境变量或挂载文件；普通字面量与 config:// 引用原样返回。
func ExpandInlineValue(val string) (string, error) {
	if !IsDirectSource(val) {
		return val, nil
	}
	return resolveSourceTarget(strings.TrimSpace(val))
}

// ExpandConfig 在配置加载阶段统一展开全树（data.*、logger.*、trace.*、metrics.*、mq.*、upload.* 及 extra.**）中的 env:// 与 file:// 凭据源，
// 同时保留 extra.credentials 映射及以 Ref/_ref 结尾的延迟凭据引用字段交由运行期 Resolve 按需解析。
func ExpandConfig(c *config.Config) error {
	if c == nil {
		return nil
	}
	expandField := func(fieldPath string, target *string) error {
		if target == nil || !IsDirectSource(*target) {
			return nil
		}
		resolved, err := ExpandInlineValue(*target)
		if err != nil {
			return fmt.Errorf("%s: %w", fieldPath, err)
		}
		*target = resolved
		return nil
	}
	expandMap := func(fieldPath string, m map[string]string) error {
		for k, v := range m {
			if !IsDirectSource(v) {
				continue
			}
			resolved, err := ExpandInlineValue(v)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", fieldPath, k, err)
			}
			m[k] = resolved
		}
		return nil
	}

	if d := c.Data; d != nil {
		if err := expandField("data.secret", &d.Secret); err != nil {
			return err
		}
		if d.Database != nil {
			if err := expandField("data.database.source", &d.Database.Source); err != nil {
				return err
			}
		}
		if d.Redis != nil {
			if err := expandField("data.redis.password", &d.Redis.Password); err != nil {
				return err
			}
		}
		if d.Search != nil {
			if err := expandField("data.search.password", &d.Search.Password); err != nil {
				return err
			}
		}
		if d.ObjectStore != nil {
			if err := expandField("data.objectStore.secretId", &d.ObjectStore.SecretId); err != nil {
				return err
			}
			if err := expandField("data.objectStore.secretKey", &d.ObjectStore.SecretKey); err != nil {
				return err
			}
		}
	}
	if u := c.Upload; u != nil {
		if err := expandField("upload.secretId", &u.SecretId); err != nil {
			return err
		}
		if err := expandField("upload.secretKey", &u.SecretKey); err != nil {
			return err
		}
	}
	if l := c.Logger; l != nil {
		if err := expandField("logger.accessKey", &l.AccessKey); err != nil {
			return err
		}
		if err := expandField("logger.accessSecret", &l.AccessSecret); err != nil {
			return err
		}
		if err := expandField("logger.token", &l.Token); err != nil {
			return err
		}
		if err := expandField("logger.password", &l.Password); err != nil {
			return err
		}
		if err := expandMap("logger.headers", l.Headers); err != nil {
			return err
		}
	}
	if t := c.Trace; t != nil {
		if t.Auth != nil {
			if err := expandField("trace.auth.token", &t.Auth.Token); err != nil {
				return err
			}
			if err := expandField("trace.auth.password", &t.Auth.Password); err != nil {
				return err
			}
		}
		if err := expandMap("trace.headers", t.Headers); err != nil {
			return err
		}
	}
	if m := c.Metrics; m != nil {
		if err := expandMap("metrics.headers", m.Headers); err != nil {
			return err
		}
	}
	if mq := c.Mq; mq != nil && mq.Pulsar != nil {
		if err := expandField("mq.pulsar.authentication", &mq.Pulsar.Authentication); err != nil {
			return err
		}
	}
	if c.Extra != nil {
		if err := expandStructPB("extra", c.Extra); err != nil {
			return err
		}
	}
	return nil
}

func isDeferredReferenceKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	return strings.HasSuffix(lower, "ref") || strings.HasSuffix(lower, "_refs") || strings.HasSuffix(lower, "refs")
}

func expandStructPB(prefix string, st *structpb.Struct) error {
	if st == nil {
		return nil
	}
	for key, val := range st.Fields {
		if val == nil {
			continue
		}
		// extra.credentials 是命名凭据注册表，保留原始 env:// / file:// 引用供运行期 Resolve 按需解析与轮换。
		if prefix == "extra" && key == "credentials" {
			continue
		}
		if isDeferredReferenceKey(key) {
			continue
		}
		nextPath := prefix + "." + key
		if err := expandValuePB(nextPath, val); err != nil {
			return err
		}
	}
	return nil
}

func expandValuePB(fieldPath string, val *structpb.Value) error {
	if val == nil {
		return nil
	}
	switch kind := val.Kind.(type) {
	case *structpb.Value_StringValue:
		if !IsDirectSource(kind.StringValue) {
			return nil
		}
		resolved, err := ExpandInlineValue(kind.StringValue)
		if err != nil {
			return fmt.Errorf("%s: %w", fieldPath, err)
		}
		kind.StringValue = resolved
	case *structpb.Value_StructValue:
		return expandStructPB(fieldPath, kind.StructValue)
	case *structpb.Value_ListValue:
		if kind.ListValue == nil {
			return nil
		}
		for idx, item := range kind.ListValue.Values {
			if err := expandValuePB(fmt.Sprintf("%s[%d]", fieldPath, idx), item); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveConfiguredKey(name string, configured map[string]string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(configured) == 0 {
		return "", ErrNotFound
	}
	target, exists := configured[name]
	if !exists {
		return "", ErrNotFound
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", ErrEmptyValue
	}
	if IsDirectSource(target) {
		return resolveSourceTarget(target)
	}
	return target, nil
}

func resolveSourceTarget(target string) (string, error) {
	if envName, ok := strings.CutPrefix(target, "env://"); ok {
		envName = strings.TrimSpace(envName)
		if envName == "" {
			return "", ErrUnsupportedRef
		}
		val := strings.TrimSpace(os.Getenv(envName))
		if val == "" {
			return "", ErrEmptyValue
		}
		return val, nil
	}
	if filePath, ok := strings.CutPrefix(target, "file://"); ok {
		filePath = strings.TrimSpace(filePath)
		if filePath == "" {
			return "", ErrUnsupportedRef
		}
		raw, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			return "", ErrReadFailed
		}
		val := strings.TrimSpace(string(raw))
		if val == "" {
			return "", ErrEmptyValue
		}
		return val, nil
	}
	return "", ErrUnsupportedRef
}
