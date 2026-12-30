package objectstore

import (
	"fmt"

	"github.com/zhixingdx/public/api/config/v1"
	"google.golang.org/grpc"
)

// NewFromConfig 根据配置创建 ObjectStore 实例并返回资源清理函数。
func NewFromConfig(c *config.Config) (ObjectStore, func(), error) {
	return NewFromConfigWithConn(c, nil)
}

// NewFromConfigWithConn 根据配置创建 ObjectStore，在 static 模式下若传入非空 staticConn 则直接复用该连接避免重复拨号。
func NewFromConfigWithConn(c *config.Config, staticConn *grpc.ClientConn) (ObjectStore, func(), error) {
	noop := func() {}
	if c == nil || c.Data == nil || c.Data.ObjectStore == nil {
		return nil, noop, nil
	}
	osc := c.Data.ObjectStore
	if osc.GetS3Presign().GetConfirmTemporary() && (osc.GetMode() != "static" || osc.GetService() == "" || len(osc.GetS3Presign().GetMatchPrefixes()) == 0) {
		return nil, nil, fmt.Errorf("临时上传确认需要 static 模式、服务名和预签名匹配前缀")
	}

	switch osc.Mode {
	case "static":
		staticCfg := &StaticConfig{
			Endpoint: resolveStaticEndpoint(c, osc),
			Service:  osc.Service,
			Host:     osc.Host,
		}
		if staticConn != nil {
			store, err := NewStaticStoreWithConn(staticCfg, staticConn)
			if err != nil {
				return nil, nil, err
			}
			return store, noop, nil
		}
		return NewStaticStoreWithConfig(staticCfg, c)
	default:
		store, err := NewS3Store(&S3Config{
			Provider:  osc.Provider,
			SecretID:  osc.SecretId,
			SecretKey: osc.SecretKey,
			Region:    osc.Region,
			Bucket:    osc.Bucket,
			Endpoint:  osc.Endpoint,
			Host:      osc.Host,
		})
		if err != nil {
			return nil, nil, err
		}
		return store, noop, nil
	}
}

// resolveStaticEndpoint 解析 static 模式下的 endpoint，优先使用 data.objectStore.staticEndpoint，否则回退 services["base-static"]。
func resolveStaticEndpoint(c *config.Config, osc *config.ObjectStoreConf) string {
	if osc != nil && osc.StaticEndpoint != "" {
		return osc.StaticEndpoint
	}
	if c != nil && c.Services != nil {
		return c.Services["base-static"]
	}
	return ""
}
