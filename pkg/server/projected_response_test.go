package server

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	pb "github.com/zhixingdx/public/api/shared/operations/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestProjectedJSONKeepsEnvelopeAndOmitsUnassignedRowFields(t *testing.T) {
	opts := protojson.MarshalOptions{EmitUnpopulated: true, UseProtoNames: true}
	for _, rows := range [][]*pb.ActivityCategoryDetailReply{nil, {{Id: "category", Name: "公开"}}} {
		raw, err := projectedJSON(opts, &pb.ActivityCategoryListReply{Data: rows, Count: int64(len(rows)), Page: 1, PageSize: 20})
		require.NoError(t, err)
		var result struct {
			Data  []map[string]any `json:"data"`
			Count *string          `json:"count"`
		}
		require.NoError(t, json.Unmarshal(raw, &result))
		require.NotNil(t, result.Count)
		require.NotNil(t, result.Data)
		require.Len(t, result.Data, len(rows))
		if len(rows) > 0 {
			require.Equal(t, map[string]any{"id": "category", "name": "公开"}, result.Data[0])
		}
	}
}
