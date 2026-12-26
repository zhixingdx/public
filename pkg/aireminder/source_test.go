package aireminder

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	pb "github.com/zhixingdx/public/api/shared/task/v1"
)

func TestReminderKeyAndRound(t *testing.T) {
	for _, action := range []string{BindingExpiring, BindingInvalid, BindingDependency, BindingBudget, RunBudget, RunSettlement, EvalBudget, EvalSettlement} {
		k := Key(action, "AbC9-_")
		require.True(t, ValidKey(k))
		require.NotEmpty(t, Permission(action))
		for _, status := range []string{"pending", "unneeded", "revoked"} {
			q := Todo(k, "sample", "owner", 2, status, 1600000000)
			require.NotNil(t, q)
			require.Zero(t, k.Generation)
			ack := &pb.SourceReceipt{TaskID: "task", Status: q.Status, Generation: q.Key.Generation, SourceRevision: q.SourceRevision, EventID: q.EventID}
			require.True(t, ValidReceipt(ack))
			ack.SourceRevision++
			require.False(t, ValidReceipt(ack))
			ack.Generation = math.MaxInt64
			require.False(t, ValidReceipt(ack))
		}
	}
	for _, raw := range []string{"", " ", "https://x", "a.b", "..", "a/b", "1234567890123456", "a?b", "a#b"} {
		require.False(t, ValidKey(Key(RunBudget, raw)))
	}
	require.False(t, ValidKey(Key("open", "a")))
	require.False(t, ValidKey(nil))
	require.True(t, ValidReceipt(&pb.SourceReceipt{Missing: true}))
	require.False(t, ValidReceipt(&pb.SourceReceipt{Missing: true, Generation: 1}))
	k := Key(EvalSettlement, "batch")
	require.Nil(t, Todo(k, "sample", "owner", 1, "pending", 0))
	require.Nil(t, Todo(k, "sample", "owner", 1, "completed", 0))
	require.Nil(t, Todo(k, "sample", "owner", math.MaxInt64, "pending", 123))
}
