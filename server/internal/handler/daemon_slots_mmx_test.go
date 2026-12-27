package handler

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
)

// M-1190: an older daemon reports no slot count and leaves no key behind.
func TestStampDaemonSlotsMMX(t *testing.T) {
	metadata := map[string]any{}
	stampDaemonSlotsMMX(metadata, 0)
	if _, ok := metadata[service.DaemonSlotsMetadataKey]; ok {
		t.Fatal("zero slot count must not be stored")
	}
	stampDaemonSlotsMMX(metadata, 3)
	if got := metadata[service.DaemonSlotsMetadataKey]; got != 3 {
		t.Fatalf("slot count = %v, want 3", got)
	}
}
