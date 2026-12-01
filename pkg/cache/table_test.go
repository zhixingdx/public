package cache

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/fault"
	"testing"
	"time"
)

type emptyMarker struct {
	Cache
	marked bool
}

func (m *emptyMarker) SetEmpty(context.Context, string, time.Duration) error {
	m.marked = true
	return nil
}

func TestRefreshCachesOnlyConfirmedAbsence(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"not found", fault.ErrorNotFound("channel"), true},
		{"database unavailable", errors.New("database unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := new(emptyMarker)
			content := &TableContent[string]{IsPreventPenetration: true, GetKey: func(key string) string { return key }, GetValue: func(string) (string, error) { return "", tc.err }}
			err := SetTableCache(context.Background(), &Table{cache: store}, content, "channel")
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.want, store.marked)
		})
	}
}
