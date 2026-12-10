package driver

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
)

func TestOpenValidatesConfigWithoutFatalExit(t *testing.T) {
	_, _, _, err := Open(nil)
	require.ErrorContains(t, err, "data.database")

	_, _, _, err = Open(&config.Database{Driver: "mysql", Source: "   "})
	require.ErrorContains(t, err, "data.database.source")

	_, _, _, err = Open(&config.Database{Driver: "postgres", Source: "postgres://localhost/test"}, "mysql")
	require.ErrorContains(t, err, "不支持的数据库驱动")

	_, _, _, err = Open(&config.Database{Driver: "oracle", Source: "dsn"})
	require.ErrorContains(t, err, "不支持的数据库驱动")
}
