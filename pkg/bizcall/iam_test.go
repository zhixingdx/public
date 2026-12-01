package bizcall_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/apicommon/v1"
	"github.com/zhixingdx/public/pkg/bizcall"
)

// BizCallRequest 通过完整业务键寻址；BizCall 在对象创建前允许暂缺对象 ID。
func TestBizCallValidation(t *testing.T) {
	validate, err := protovalidate.New()
	require.NoError(t, err)
	call := &apicommon.BizCall{Service: "orders", Action: "verify"}
	read := &apicommon.BizCallRequest{Service: call.Service, Action: call.Action}
	require.True(t, bizcall.Valid(call))
	require.Error(t, validate.Validate(read))

	read.BizId = strings.Repeat("x", 127)
	require.NoError(t, validate.Validate(read))
	read.BizId += "x"
	require.Error(t, validate.Validate(read))
}
