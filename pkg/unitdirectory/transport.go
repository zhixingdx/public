package unitdirectory

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// MaxAge 从主库快照开始时计算，不因重试或读取而延长。
const MaxAge = 90 * time.Second
const maxPayload = 16 << 20
const format = "unit-directory/v1"

var (
	ErrUnavailable = errors.New("单位目录缺失、过期或未通过校验")
	ErrSuperseded  = errors.New("单位目录已发布更新版本")
)

type document struct {
	Format  string   `json:"format"`
	Project string   `json:"project"`
	Version int64    `json:"version"`
	Realms  []string `json:"realms"`
	Units   []Unit   `json:"units"`
}

// key 按项目隔离单位目录在缓存中的位置。
func key(project string) string { return "unit-directory:v1:" + project }

// fresh 依据观察时刻和当前时间判断版本是否仍然有效。
func fresh(version int64, now time.Time) bool {
	age := now.Sub(time.UnixMicro(version))
	return version > 0 && age >= -5*time.Second && age < MaxAge
}

// keyBytes 核对目录连接、项目和密钥角色后读取指定材料。
func keyBytes(db redis.UniversalClient, project, path, role string) ([]byte, error) {
	if db == nil || project == "" || strings.TrimSpace(project) != project || len(project) > 128 || path == "" {
		return nil, errors.New("单位目录需要 Redis、项目名及独立密钥文件")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != role || len(strings.TrimSpace(string(rest))) != 0 {
		return nil, errors.New("单位目录密钥文件类型不符")
	}
	return block.Bytes, nil
}

type Publisher struct {
	db      redis.UniversalClient
	project string
	signer  ed25519.PrivateKey
}

// NewPublisher 加载专属私钥并建立目录发布端。
func NewPublisher(db redis.UniversalClient, project, privateKeyFile string) (*Publisher, error) {
	der, err := keyBytes(db, project, privateKeyFile, "PRIVATE KEY")
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	signer, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("单位目录签发需要 PKCS#8 Ed25519 私钥")
	}
	return &Publisher{db: db, project: project, signer: signer}, nil
}

// 完整快照以单键原子替换。比较的是读取主库的时刻，同版本的重试只接受完全一致的内容。
var publish = redis.NewScript(`
local old=redis.call("HGET",KEYS[1],"version")
if old then
 if old==ARGV[1] and redis.call("HGET",KEYS[1],"signature")==ARGV[3] then return 1 end
 if tonumber(old)>=tonumber(ARGV[1]) then return 0 end
end
redis.call("HSET",KEYS[1],"version",ARGV[1],"payload",ARGV[2],"signature",ARGV[3])
redis.call("PEXPIRE",KEYS[1],ARGV[4])
return 1
`)

// Publish 按观察版本提交签名快照，避免旧写入覆盖新版本。
func (p *Publisher) Publish(ctx context.Context, observedAt time.Time, s *Snapshot) error {
	if s == nil || !fresh(observedAt.UnixMicro(), time.Now()) {
		return ErrUnavailable
	}
	doc := document{Format: format, Project: p.project, Version: observedAt.UnixMicro(), Realms: slices.Sorted(maps.Keys(s.realms))}
	for _, id := range slices.Sorted(maps.Keys(s.units)) {
		doc.Units = append(doc.Units, s.units[id])
	}
	payload, err := json.Marshal(doc)
	if err != nil || len(payload) > maxPayload {
		return errInvalid
	}
	signature := ed25519.Sign(p.signer, payload)
	ttl := time.Until(observedAt.Add(MaxAge)).Milliseconds()
	if ttl <= 0 {
		return ErrUnavailable
	}
	ok, err := publish.Run(ctx, p.db, []string{key(p.project)}, doc.Version, payload, signature, ttl).Int()
	if err != nil {
		return err
	}
	if ok != 1 {
		return ErrSuperseded
	}
	return nil
}

type Reader struct {
	db      redis.UniversalClient
	project string
	public  ed25519.PublicKey
	mu      sync.RWMutex
	version int64
	current *Snapshot
}

// NewReader 加载目录公钥供消费方校验已发布数据。
func NewReader(db redis.UniversalClient, project, publicKeyFile string) (*Reader, error) {
	der, err := keyBytes(db, project, publicKeyFile, "PUBLIC KEY")
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	public, ok := parsed.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, errors.New("单位目录验证需要 PKIX Ed25519 公钥")
	}
	return &Reader{db: db, project: project, public: public}, nil
}

// Snapshot 仅在版本前进时读取并校验大字段。同一实例拒绝水位回退，
// Redis 不可用、数据过期和错误签名都不能使用旧缓存授权。
func (r *Reader) Snapshot(ctx context.Context) (*Snapshot, error) {
	// 用发起读取前的水位判断回退。读版本号期间若另一请求已装入更新目录，
	// 本次请求直接复用更新的已验签快照，避免每轮发布瞬间误拒。
	r.mu.RLock()
	minimum := r.version
	r.mu.RUnlock()
	v, err := r.db.HGet(ctx, key(r.project), "version").Int64()
	if err != nil || v < minimum || !fresh(v, time.Now()) {
		return nil, ErrUnavailable
	}
	r.mu.RLock()
	current, seen := r.current, r.version
	r.mu.RUnlock()
	if v <= seen && fresh(seen, time.Now()) {
		return current, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if v <= r.version && fresh(r.version, time.Now()) {
		return r.current, nil
	}
	values, err := r.db.HMGet(ctx, key(r.project), "version", "payload", "signature").Result()
	if err != nil || len(values) != 3 {
		return nil, ErrUnavailable
	}
	version, _ := values[0].(string)
	payload, _ := values[1].(string)
	sig, _ := values[2].(string)
	if len(payload) > maxPayload || len(sig) != ed25519.SignatureSize || !ed25519.Verify(r.public, []byte(payload), []byte(sig)) {
		return nil, ErrUnavailable
	}
	var d document
	if json.Unmarshal([]byte(payload), &d) != nil || d.Format != format || d.Project != r.project || d.Version < v || d.Version <= r.version || strconv.FormatInt(d.Version, 10) != version {
		return nil, ErrUnavailable
	}
	s, err := NewSnapshot(d.Realms, d.Units)
	if err != nil || !fresh(d.Version, time.Now()) {
		return nil, ErrUnavailable
	}
	r.current, r.version = s, d.Version
	return s, nil
}
