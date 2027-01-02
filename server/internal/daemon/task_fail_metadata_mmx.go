package daemon

import "github.com/multica-ai/multica/server/pkg/protocol"

// withRunMetadataMMX copies the run's init-context and session metadata onto a
// failure report so a failed run keeps them (M-1347).
func withRunMetadataMMX(report terminalTaskReport, result TaskResult) terminalTaskReport {
	report.initContext = result.InitContext
	report.sessionStart = result.SessionStart
	report.sessionStartReason = result.SessionStartReason
	report.lastContextTokens = result.LastContextTokens
	report.model = result.Model
	return report
}

// setFailRunMetadataMMX forwards that metadata on the wire (M-1347).
func setFailRunMetadataMMX(req *protocol.TaskFailRequest, report terminalTaskReport) {
	req.InitContext = report.initContext
	req.SessionStart = report.sessionStart
	req.Model = report.model
	req.LastContextTokens = report.lastContextTokens
}
