package objectstore

import (
	"fmt"

	"github.com/zhixingdx/public/api/config"
)

// NewFromConfig 根据配置创建 ObjectStore 实例
// 在 wire 中使用: wire.NewSet(objectstore.NewFromConfig)
func NewFromConfig(c *config.Config) (ObjectStore, error) {
	if c.Data == nil || c.Data.ObjectStore == nil {
		return nil, nil
	}
	osc := c.Data.ObjectStore
	if osc.GetS3Presign().GetConfirmTemporary() && (osc.GetMode() != "static" || osc.GetService() == "" || len(osc.GetS3Presign().GetMatchPrefixes()) == 0) {
		return nil, fmt.Errorf("临时上传确认需要 static 模式、服务名和预签名匹配前缀")
	}

	switch osc.Mode {
	case "static":
		staticEndpoint := resolveStaticEndpoint(c, osc)
		return NewStaticStore(&StaticConfig{
			Endpoint: staticEndpoint,
			Service:  osc.Service,
			Host:     osc.Host,
		})
	default:
		return NewS3Store(&S3Config{
			Provider:  osc.Provider,
			SecretID:  osc.SecretID,
			SecretKey: osc.SecretKey,
			Region:    osc.Region,
			Bucket:    osc.Bucket,
			Endpoint:  osc.Endpoint,
			Host:      osc.Host,
		})
	}
}

// resolveStaticEndpoint 解析 static 模式下的 endpoint。
// 优先使用 data.objectStore.staticEndpoint；
// 若未配置，则回退使用 services["base-static"]。
func resolveStaticEndpoint(c *config.Config, osc *config.ObjectStoreConf) string {
	if osc != nil && osc.StaticEndpoint != "" {
		return osc.StaticEndpoint
	}
	if c != nil && c.Services != nil {
		return c.Services["base-static"]
	}
	return ""
}
