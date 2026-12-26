package handler

import "github.com/multica-ai/multica/server/internal/service"

// stampDaemonSlotsMMX keeps the daemon's execution slot count on the runtime
// row, where tier routing reads it (M-1190). Older daemons send none.
func stampDaemonSlotsMMX(metadata map[string]any, slots int) {
	if slots > 0 {
		metadata[service.DaemonSlotsMetadataKey] = slots
	}
}
