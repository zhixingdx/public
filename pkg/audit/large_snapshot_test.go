package audit

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	common "github.com/zhixingdx/public/api/apicommon/v1"
)

func TestArchiveEnvelopePreservesInlineAndAuthenticatesLargeBodies(t *testing.T) {
	record := &Record{CaptureMode: "resource_snapshot", DeleteMode: "soft", BizCall: &common.BizCall{BizId: "row"}}
	for _, size := range []int{inlineSnapshotLimit, inlineSnapshotLimit + 1} {
		base := `{"content":"","id":"row","tenantID":"east"}`
		record.Snapshot = strings.Replace(base, `""`, `"`+strings.Repeat("x", size-len(base))+`"`, 1)
		envelope, body, err := archiveEnvelope(record)
		require.NoError(t, err)
		if size == inlineSnapshotLimit {
			require.Same(t, record, envelope)
			require.Empty(t, body)
			continue
		}
		require.Equal(t, record.Snapshot, body)
		require.NotContains(t, envelope.Snapshot, "content")
		var ref archiveReference
		require.NoError(t, json.Unmarshal([]byte(envelope.Snapshot), &ref))
		require.Equal(t, size, ref.Body.Size)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(body))), ref.Body.SHA256)
		require.Equal(t, "row", ParseSnapshotID(ref.ID))
		require.Equal(t, "east", ValueText(ref.TenantID))
		_, err = CanonicalValue([]byte(body))
		require.ErrorIs(t, err, ErrProjection)
	}
	large := strings.Repeat("x", inlineSnapshotLimit)
	for _, invalid := range []string{
		`{"id":"other","content":"` + large + `"}`,
		`{"id":"row","extra":{"password":"x"},"content":"` + large + `"}`,
		`{"id":"row","$oipivotArchive":{"bytes":1}}`,
	} {
		record.Snapshot = invalid
		_, _, err := archiveEnvelope(record)
		require.ErrorIs(t, err, ErrProjection)
	}
}
