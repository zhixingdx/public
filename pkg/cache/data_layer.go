package cache

import (
	"github.com/redis/go-redis/v9"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/logger/kratoslog"
	"golang.org/x/sync/singleflight"
)

// NewDataRedisCache 只给通用缓存设置前缀，具体写入自行指定有效期。
func NewDataRedisCache(c *config.Config, client redis.UniversalClient, common *lang.CommonLang, logger log.Logger) Cache {
	return NewRedisCache(client, c.GetData().GetCache().GetPrefix(), common, logger)
}

// NewDataSingleFlight 为 Data 层提供业务查询去重。
func NewDataSingleFlight() *singleflight.Group {
	return &singleflight.Group{}
}

// NewDataTableCache 基于 redisCache 与 data.cache 配置组装表格缓存。
func NewDataTableCache(c *config.Config, redisCache Cache, logger log.Logger) *Table {
	expireSec := c.GetData().GetCache().EffectiveExpirationSeconds()
	return NewTable(redisCache, expireSec, log.NewHelper(log.With(logger, "layer", "data")))
}
