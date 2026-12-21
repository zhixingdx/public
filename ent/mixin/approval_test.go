package mixin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApprovalStorage(t *testing.T) {
	for _, head := range []bool{true, false} {
		b := ApprovalBinding{Start: 10, ExistingRealm: head, OnHead: head}
		names := map[string]bool{}
		for _, f := range b.Fields() {
			d := f.Descriptor()
			names[d.Name] = true
			switch d.Name {
			case "commandID":
				require.Equal(t, head, d.Optional)
				require.Nil(t, d.Default)
			case "submission":
				require.True(t, d.Sensitive)
				require.True(t, d.Optional)
			}
		}
		require.True(t, names["commandID"] && names["submission"])
		require.Equal(t, !head, names["realm"])
		require.True(t, b.Indexes()[1].Descriptor().Unique)
	}
}
