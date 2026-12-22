package mixin

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/ent/ann"
)

func TestApprovalStorage(t *testing.T) {
	for _, head := range []bool{true, false} {
		b := ApprovalBinding{Start: 10, ExistingRealm: head, OnHead: head}
		names := map[string]bool{}
		numbers := map[int]bool{}
		for _, f := range b.Fields() {
			d := f.Descriptor()
			require.False(t, names[d.Name])
			names[d.Name] = true
			a := d.Annotations[0].(ann.Field)
			require.True(t, a.OnlyData)
			require.False(t, numbers[a.PbIndex])
			numbers[a.PbIndex] = true
			switch d.Name {
			case "commandID":
				require.Equal(t, head, d.Optional)
				require.Nil(t, d.Default)
			case "submission":
				require.True(t, d.Sensitive)
				require.True(t, d.Optional)
			}
		}
		for i := 10; i < 32; i++ {
			require.Equal(t, !head || i != 18, numbers[i])
		}
		for _, name := range []string{"commandID", "submission", "decisionID", "approvalState", "executionState", "executionRevision", "bindingHash", "processVersionID", "schemaVersionID", "requestDigest", "materialDigest", "businessDigest", "relatedInstanceID", "identityCode"} {
			require.True(t, names[name], name)
		}
		require.Equal(t, !head, names["realm"])
		require.True(t, b.Indexes()[1].Descriptor().Unique)
	}
}

func TestApprovalExecutionStorage(t *testing.T) {
	b := ApprovalExecution{}
	for _, f := range b.Fields() {
		d := f.Descriptor()
		a := d.Annotations[0].(ann.Field)
		require.True(t, a.OnlyData, d.Name)
		require.Equal(t, d.Name == "decisionKey", d.Sensitive)
	}
	key := b.Indexes()[0].Descriptor()
	require.True(t, key.Unique)
	require.Equal(t, []string{"tenantID", "realm", "action", "instanceID", "round", "decisionID", "revision"}, key.Fields)
	require.Equal(t, []string{"confirmedAt", "nextAt", "leaseUntil", "id"}, b.Indexes()[1].Descriptor().Fields)
}
