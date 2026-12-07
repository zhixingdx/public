package credentialref

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
	"google.golang.org/protobuf/types/known/structpb"
)

func structpbFromJSON(raw string) (*structpb.Struct, error) {
	var st structpb.Struct
	if err := st.UnmarshalJSON([]byte(raw)); err != nil {
		return nil, err
	}
	return &st, nil
}

func TestResolveEnforcesTrustBoundariesAndRedactsPaths(t *testing.T) {
	secretFile := filepath.Join(t.TempDir(), "token.secret")
	require.NoError(t, os.WriteFile(secretFile, []byte("  file-secret-123 \n"), 0600))
	t.Setenv("OIPIVOT_TEST_CRED_SECRET", "  env-secret-456 ")

	configured := map[string]string{
		"inline-key": "inline-secret",
		"env-key":    "env://OIPIVOT_TEST_CRED_SECRET",
		"file-key":   "file://" + secretFile,
		"empty-key":  "   ",
	}

	// 1. API/DB 可写场景（AllowDirectSource=false）：拒绝直传 env:// 与 file://，仅允许命名配置键。
	_, err := Resolve("env://OIPIVOT_TEST_CRED_SECRET", Options{Configured: configured, AllowBareKey: true})
	require.ErrorIs(t, err, ErrUnsupportedRef)

	_, err = Resolve("file://"+secretFile, Options{Configured: configured, AllowBareKey: true})
	require.ErrorIs(t, err, ErrUnsupportedRef)

	// 命名配置键内部指向 env:// / file:// / inline 时正常解析。
	val, err := Resolve("env-key", Options{Configured: configured, AllowBareKey: true})
	require.NoError(t, err)
	require.Equal(t, "env-secret-456", val)

	val, err = Resolve("config://file-key", Options{Configured: configured})
	require.NoError(t, err)
	require.Equal(t, "file-secret-123", val)

	val, err = Resolve("inline-key", Options{Configured: configured, AllowBareKey: true})
	require.NoError(t, err)
	require.Equal(t, "inline-secret", val)

	// 未注册裸字符串严禁原样当作明文凭据返回。
	_, err = Resolve("unregistered-raw-secret", Options{Configured: configured, AllowBareKey: true})
	require.ErrorIs(t, err, ErrNotFound)

	// 2. 部署受控场景（AllowDirectSource=true）：支持 env:// 与 file://，且读取失败不回显文件路径。
	val, err = Resolve("file://"+secretFile, Options{AllowDirectSource: true})
	require.NoError(t, err)
	require.Equal(t, "file-secret-123", val)

	missingPath := filepath.Join(t.TempDir(), "sensitive-container-path", "missing.key")
	_, err = Resolve("file://"+missingPath, Options{AllowDirectSource: true})
	require.ErrorIs(t, err, ErrReadFailed)
	require.False(t, strings.Contains(err.Error(), "sensitive-container-path"), "错误信息不得回显容器内文件路径")

	// 3. 可选凭据场景（AllowEmpty=true）。
	val, err = Resolve("   ", Options{AllowEmpty: true})
	require.NoError(t, err)
	require.Equal(t, "", val)

	_, err = Resolve("   ", Options{AllowEmpty: false})
	require.ErrorIs(t, err, ErrEmptyRef)
}

func TestExpandConfigExpandsDirectSecretsWhilePreservingDeferredRefs(t *testing.T) {
	dir := t.TempDir()
	dsnFile := filepath.Join(dir, "mysql-dsn")
	require.NoError(t, os.WriteFile(dsnFile, []byte("root:s3cr3t@tcp(db:3306)/app?parseTime=true\n"), 0600))
	openimFile := filepath.Join(dir, "openim-secret")
	require.NoError(t, os.WriteFile(openimFile, []byte("openim-prod-secret\n"), 0600))
	t.Setenv("OIPIVOT_TEST_REDIS_PWD", "redis-env-pwd")
	t.Setenv("OIPIVOT_TEST_AES_KEY", "0123456789abcdef0123456789abcdef")

	extra, err := structpbFromJSON(`{
		"openim": {"secret": "file://` + openimFile + `"},
		"credentials": {"openai": "env://UNSET_LAZY_ENV_OK"},
		"vectorProviders": {"milvus": {"credentialRef": "file:///nonexistent/deferred/until/resolve"}},
		"initStorageProfiles": {"data": [{"credentialRef": "env://UNSET_SEED_REF_OK"}]}
	}`)
	require.NoError(t, err)

	cfg := &config.Config{
		Data: &config.Data{
			Secret:   "env://OIPIVOT_TEST_AES_KEY",
			Database: &config.Database{Source: "file://" + dsnFile},
			Redis:    &config.Redis{Password: "env://OIPIVOT_TEST_REDIS_PWD"},
		},
		Extra: extra,
	}
	require.NoError(t, ExpandConfig(cfg))
	require.Equal(t, "0123456789abcdef0123456789abcdef", cfg.Data.Secret)
	require.Equal(t, "root:s3cr3t@tcp(db:3306)/app?parseTime=true", cfg.Data.Database.Source)
	require.Equal(t, "redis-env-pwd", cfg.Data.Redis.Password)
	require.Equal(t, "openim-prod-secret", cfg.Extra.Fields["openim"].GetStructValue().Fields["secret"].GetStringValue())
	// 延迟引用键与 credentials 注册表保持原样，交由运行期 Resolve 按需读取。
	require.Equal(t, "env://UNSET_LAZY_ENV_OK", cfg.Extra.Fields["credentials"].GetStructValue().Fields["openai"].GetStringValue())
	require.Equal(t, "file:///nonexistent/deferred/until/resolve", cfg.Extra.Fields["vectorProviders"].GetStructValue().Fields["milvus"].GetStructValue().Fields["credentialRef"].GetStringValue())

	require.ErrorIs(t, ValidateAPIReference("file://"+openimFile, map[string]string{"openai": "inline"}, true, false), ErrUnsupportedRef)
	require.NoError(t, ValidateAPIReference("config://openai", map[string]string{"openai": "inline"}, false, false))
}
