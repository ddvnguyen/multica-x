package handler

import (
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// sanitizeTaskFailMetadataMMX strips bytes PostgreSQL cannot store from the
// run metadata a failure report carries (M-1347).
func sanitizeTaskFailMetadataMMX(req *protocol.TaskFailRequest) {
	req.SessionStart = util.SanitizeTextForPostgres(req.SessionStart)
	req.SessionStartReason = util.SanitizeTextForPostgres(req.SessionStartReason)
	req.Model = util.SanitizeTextForPostgres(req.Model)
	req.InitContext = sanitizeEmbeddedJSON(req.InitContext)
}
