package preference

import (
	"context"
	"errors"
	"math"

	"github.com/zhixingdx/public/pkg/cache"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
)

// Service 在同一个账号目录内复用，读缓存和降级并发上限由该服务实例共享。
type Service struct {
	repo     Repo
	quota    QuotaClient
	table    *cache.Table
	log      *log.Helper
	fallback chan struct{}
}

// New 使用已有 Redis 连接与前缀，为偏好单独设置 30 分钟缓存上限。
func New(repo Repo, c cache.Cache, logger log.Logger) *Service {
	helper := log.NewHelper(log.With(logger, "component", "preference"))
	return &Service{repo: repo, table: cache.NewTable(preferenceCache{c}, 1800, helper),
		log: helper, fallback: make(chan struct{}, 8)}
}

// BatchGet 先核对整批键的格式和归属，再读取本人偏好。结果顺序与请求一一对应。
func (s *Service) BatchGet(ctx context.Context, owner Owner, channel string, items []Query) ([]Snapshot, error) {
	if len(items) == 0 || len(items) > MaxBatch {
		return nil, ErrInvalid
	}
	keys := make([]Key, len(items))
	known := make(map[Key]*int64, len(items))
	for i, item := range items {
		key, err := resolve(owner, channel, item.Kind, item.PreferenceKey)
		if err != nil {
			return nil, err
		}
		if _, found := known[key]; found || item.KnownRevision != nil && *item.KnownRevision < 0 {
			return nil, ErrInvalid
		}
		keys[i], known[key] = key, item.KnownRevision
	}
	rows, err := s.read(ctx, owner, keys, known)
	if err != nil {
		return nil, err
	}
	result := make([]Snapshot, len(keys))
	for i, key := range keys {
		value, found := rows[key]
		if !found {
			value = Snapshot{Kind: key.Kind, PreferenceKey: key.PreferenceKey, ChannelScope: key.ChannelScope,
				Status: "DEFAULT", SchemaVersion: schemaVersion}
		}
		if version := known[key]; version != nil {
			if *version > value.Revision {
				return nil, ErrConflict
			}
			if *version == value.Revision {
				value.Payload, value.Status = nil, "UNCHANGED"
			}
		}
		result[i] = value
	}
	return result, nil
}

// Save 整体替换一个对象。任何未登记字段、内容错误或缺失修订都会在触及存储前拒绝。
func (s *Service) Save(ctx context.Context, owner Owner, channel string, input SaveInput) (Snapshot, error) {
	key, err := resolve(owner, channel, input.Kind, input.PreferenceKey)
	if err != nil {
		return Snapshot{}, err
	}
	if input.SchemaVersion != schemaVersion {
		return Snapshot{}, ErrInvalid
	}
	payload, err := pack(owner, key, input.Payload)
	if err != nil {
		return Snapshot{}, err
	}
	return s.write(ctx, Record{Owner: owner, Key: key, SchemaVersion: schemaVersion, Payload: payload}, input.ExpectedRevision)
}

// Reset 只恢复当前对象的默认设置，保留修订以拒绝来自其他终端的过期写入。
func (s *Service) Reset(ctx context.Context, owner Owner, channel string, input ResetInput) (Snapshot, error) {
	key, err := resolve(owner, channel, input.Kind, input.PreferenceKey)
	if err != nil {
		return Snapshot{}, err
	}
	return s.write(ctx, Record{Owner: owner, Key: key, SchemaVersion: schemaVersion, Reset: true}, input.ExpectedRevision)
}

// write 不以缓存判断版本。仓储在主库内比较并负责审计，事务完成后才失效对应键。
func (s *Service) write(ctx context.Context, next Record, expected *int64) (Snapshot, error) {
	if expected == nil || *expected < 0 || *expected == math.MaxInt64 {
		return Snapshot{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	next.Revision = *expected + 1
	if *expected == 0 {
		if err := s.admitCreate(ctx, next); err != nil {
			return Snapshot{}, err
		}
	}
	row, err := s.repo.WritePreference(ctx, next, *expected)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			// 冲突表明原修订已过时，下一次读取须重新取得权威状态。
			s.invalidate(ctx, next.Owner, next.Key)
		}
		return Snapshot{}, err
	}
	s.invalidate(ctx, next.Owner, next.Key)
	if row.Key != next.Key || (row.Revision != next.Revision && row.Revision != *expected) || !row.SameValue(next) {
		return Snapshot{}, ErrUnavailable
	}
	return snapshot(next.Owner, row)
}

// snapshot 在回填前、命中后和写入回读时复核完整主体、作用域和数据协议。
func snapshot(owner Owner, row Record) (Snapshot, error) {
	actor := row.Owner
	if row.Key.ScopeKind == "account" && actor.IdentityID == "" {
		// 成员切换身份后仍使用本人账号级 UI。身份不参与这类对象的持久化或缓存定位。
		owner.IdentityID = ""
	}
	if actor != owner || row.Revision <= 0 || row.SchemaVersion != schemaVersion {
		return Snapshot{}, ErrUnavailable
	}
	value := Snapshot{Kind: row.Key.Kind, PreferenceKey: row.Key.PreferenceKey, ChannelScope: row.Key.ChannelScope,
		Revision: row.Revision, SchemaVersion: row.SchemaVersion, Status: "DEFAULT"}
	if row.Reset {
		if len(row.Payload) != 0 {
			return Snapshot{}, ErrUnavailable
		}
		return value, nil
	}
	value.Status, value.Payload = "VALUE", decodePayload(row.Payload)
	if _, err := pack(row.Owner, row.Key, value.Payload); err != nil {
		return Snapshot{}, ErrUnavailable
	}
	return value, nil
}
