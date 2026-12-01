package mixin

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestWorkflowRequestJSON(t *testing.T) {
	// 覆盖队列、Duration、Payload 和 oneof，普通 encoding/json 无法恢复 oneof。
	const input = `{"workflowId":"upload-1","taskQueue":{"name":"recording"},"workflowExecutionTimeout":"300s","input":{"payloads":[{"data":"ZmlsZQ=="}]},"completionCallbacks":[{"nexus":{"url":"https://example.test/hook"}}]}`
	req := new(workflowservice.StartWorkflowExecutionRequest)
	require.NoError(t, protojson.Unmarshal([]byte(input), req))
	value, err := workflowRequestJSON.Value(req)
	require.NoError(t, err)
	require.JSONEq(t, input, value.(string))
	scan := workflowRequestJSON.ScanValue()
	require.NoError(t, scan.Scan(value))
	got, err := workflowRequestJSON.FromValue(scan)
	require.NoError(t, err)
	require.True(t, proto.Equal(req, got))
}
