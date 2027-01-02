package service

import (
	"encoding/json"

	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// buildTaskFailResult marshals the optional session metadata and init_context
// fields carried on a failure report into JSONB for agent_task_queue.result.
// Returns nil when none are set so COALESCE leaves any existing result intact.
func buildTaskFailResult(report protocol.TaskFailRequest) []byte {
	result := map[string]any{}
	if report.SessionStartReason != "" {
		result["session_start_reason"] = util.SanitizeTextForPostgres(report.SessionStartReason)
	}
	if report.SessionStart != "" {
		result["session_start"] = util.SanitizeTextForPostgres(report.SessionStart)
	}
	if report.Model != "" {
		result["model"] = util.SanitizeTextForPostgres(report.Model)
	}
	if report.LastContextTokens > 0 {
		result["last_context_tokens"] = report.LastContextTokens
	}
	if len(report.InitContext) > 0 {
		var decoded any
		if err := json.Unmarshal(report.InitContext, &decoded); err == nil {
			result["init_context"] = util.SanitizeJSONForPostgres(decoded)
		}
	}
	if len(result) == 0 {
		return nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil
	}
	return raw
}
