// Package driver 提供按配置和方言白名单统一打开 Ent SQL 驱动的入口。
package driver

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"entgo.io/ent/dialect"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/ent/driver/my"
	"github.com/zhixingdx/public/ent/driver/pg"
)

// Open 按配置打开并返回 Ent SQL 驱动、规范化后的方言名与关闭函数。
// 未显式填写 conf.Driver 时默认使用 mysql；若传入 allowedDialects 则仅允许列表内的数据库方言。
func Open(conf *config.Database, allowedDialects ...string) (dialect.Driver, string, func(), error) {
	if conf == nil {
		return nil, "", nil, errors.New("缺少 data.database 配置")
	}
	if strings.TrimSpace(conf.Source) == "" {
		return nil, "", nil, errors.New("缺少数据库连接串 data.database.source")
	}
	driverName := strings.ToLower(strings.TrimSpace(conf.Driver))
	if driverName == "" {
		driverName = dialect.MySQL
	}
	if len(allowedDialects) > 0 {
		allowed := false
		for _, item := range allowedDialects {
			if strings.EqualFold(strings.TrimSpace(item), driverName) {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, "", nil, fmt.Errorf("不支持的数据库驱动 %q（允许: %s）", conf.Driver, strings.Join(slices.Clone(allowedDialects), ", "))
		}
	}
	normalized := &config.Database{
		Driver:          driverName,
		Source:          conf.Source,
		IsTrace:         conf.IsTrace,
		MaxOpenConns:    conf.MaxOpenConns,
		MaxIdleConns:    conf.MaxIdleConns,
		ConnMaxLifetime: conf.ConnMaxLifetime,
		ConnMaxIdleTime: conf.ConnMaxIdleTime,
	}
	switch driverName {
	case dialect.MySQL:
		drv, cleanup, err := my.OpenMySQLDriver(normalized)
		return drv, driverName, cleanup, err
	case dialect.Postgres:
		drv, cleanup, err := pg.OpenPostgreSQLDriver(normalized)
		return drv, driverName, cleanup, err
	default:
		return nil, "", nil, fmt.Errorf("不支持的数据库驱动 %q", conf.Driver)
	}
}
