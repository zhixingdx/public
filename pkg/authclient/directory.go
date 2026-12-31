package authclient

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/redis/go-redis/v9"
	auth "github.com/zhixingdx/public/api/base/auth/v1"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/authaccess"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/privatefield"
)

// DirectoryConfig 每套目录使用专用 mTLS 身份、公钥集及独立的会话加密文件。
type DirectoryConfig struct {
	Mobile       *MobileGateway  `json:"mobile,omitempty"`
	Domain       identity.Domain `json:"domain"`
	Namespace    string          `json:"namespace"`
	Workload     string          `json:"workload"`
	Directory    string          `json:"directory"`
	Issuer       string          `json:"issuer"`
	Project      string          `json:"project"`
	CAFile       string          `json:"caFile"`
	CertFile     string          `json:"certFile"`
	KeyFile      string          `json:"keyFile"`
	ServerName   string          `json:"serverName"`
	JWKSFile     string          `json:"jwksFile"`
	VaultKeyFile string          `json:"vaultKeyFile"`
}

var errDirectory = errors.New("目录认证配置无效")

// Validate 核查目录角色、专属身份和会话材料是否齐备。
func (c DirectoryConfig) Validate() error {
	if (c.Mobile != nil && !c.Mobile.valid(c.Cookie())) || !meta.ValidWorkloadName(c.Workload) || !c.Cookie().valid() {
		return errDirectory
	}
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(c.Issuer, "?#") || !identity.ValidID(c.Project) || !identity.ValidID(c.Directory) {
		return errDirectory
	}
	for _, s := range []string{c.CAFile, c.CertFile, c.KeyFile, c.ServerName, c.JWKSFile, c.VaultKeyFile} {
		if s == "" || strings.TrimSpace(s) != s || strings.ContainsRune(s, 0) {
			return errDirectory
		}
	}
	if c.KeyFile == c.VaultKeyFile || c.KeyFile == c.JWKSFile || c.VaultKeyFile == c.JWKSFile {
		return errDirectory
	}
	return nil
}

type Directory struct {
	Remote   auth.AuthInternalServiceClient
	Sessions *Sessions
}

// OpenDirectory 组装目录的远端认证、验签和会话存储，并返回连接清理函数。
func OpenDirectory(c *config.Config, cfg DirectoryConfig, db redis.UniversalClient) (*Directory, func(), error) {
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	keys, err := privatefield.Load(cfg.VaultKeyFile)
	if err != nil {
		return nil, nil, errDirectory
	}
	vault, err := NewSessionVault(db, keys, cfg.Project, cfg.Workload, cfg.Directory, cfg.Cookie())
	if err != nil {
		return nil, nil, errDirectory
	}
	verify, err := authaccess.NewVerifier(authaccess.Config{Issuer: cfg.Issuer, Project: cfg.Project, Directory: cfg.Directory, Domain: cfg.Domain, Audience: cfg.Workload}, cfg.JWKSFile)
	if err != nil {
		return nil, nil, errDirectory
	}
	remote, cleanup, err := New(c, cfg.Workload, &config.ClientTls{CaFile: cfg.CAFile, CertFile: cfg.CertFile, KeyFile: cfg.KeyFile, ServerName: cfg.ServerName})
	if err != nil {
		return nil, nil, err
	}
	return &Directory{Remote: remote, Sessions: &Sessions{vault: vault, verify: verify, remote: remote}}, cleanup, nil
}

// Cookie 返回当前已打开目录在网关侧的刷新句柄命名空间。
func (d *Directory) Cookie() CookieScope {
	return d.Sessions.vault.cookie
}

// ActiveSubject 在当前目录复核账号的撤销版本与状态，不能从本地账号开关推断。
func (d *Directory) ActiveSubject(ctx context.Context, account *auth.AccountRef) (*auth.GetSubjectStateResponse, error) {
	if d == nil || d.Remote == nil {
		return nil, ErrSessionStorage
	}
	state, err := d.Remote.GetSubjectState(ctx, &auth.GetSubjectStateRequest{Account: account})
	if err != nil {
		return nil, err
	}
	if state.GetVersion() == 0 || state.GetPending() || state.GetDisabled() {
		return nil, ErrSessionExpired
	}
	return state, nil
}
