package rag

import (
	"errors"
	"testing"
)

func TestIndexCollectionRebuildBatchPendingError(t *testing.T) {
	if IsIndexCollectionRebuildBatchPending(nil) {
		t.Fatal("nil error must not match rebuild batch pending")
	}
	if IsIndexCollectionRebuildBatchPending(errors.New("plain error")) {
		t.Fatal("plain error must not match rebuild batch pending")
	}
	err := ErrorIndexCollectionRebuildBatchPending()
	if !IsIndexCollectionRebuildBatchPending(err) {
		t.Fatal("expected ErrorIndexCollectionRebuildBatchPending to match")
	}
	if err.Code != 503 || err.Reason != ReasonIndexCollectionRebuildBatchPending {
		t.Fatalf("unexpected code/reason: %d / %s", err.Code, err.Reason)
	}
}
