package daemon

import (
	"fmt"
	"regexp"
	"strings"
)

// opencodeMCPCallRE matches an opencode CodeMode MCP call inside an
// `execute` code block: "await tools.<server>.<tool>({…})".
var opencodeMCPCallRE = regexp.MustCompile(`tools\.(\w+)\.(\w+)\s*\(`)

// opencodeMCPNamesInCommand extracts MCP tool names from an opencode
// CodeMode `execute` code string. OpenCode CodeMode calls MCP tools as
// "await tools.<server>.<tool>({…})". This function returns the unique
// "<server>.<tool>" names found in the code, in first-seen order.
func opencodeMCPNamesInCommand(code string) []string {
	if code == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var result []string
	for _, m := range opencodeMCPCallRE.FindAllStringSubmatch(code, -1) {
		name := m[1] + "." + m[2]
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			result = append(result, name)
		}
	}
	return result
}

// executeCodeFromInput returns the code an opencode `execute` tool call runs.
// OpenCode 2.x CodeMode sends it as `code`; older/other shapes use
// `command`, so accept that as a fallback.
func executeCodeFromInput(input map[string]any) string {
	if input == nil {
		return ""
	}
	if code, ok := input["code"].(string); ok {
		return code
	}
	if cmd, ok := input["command"].(string); ok {
		return cmd
	}
	return ""
}

// toolUseLogLine renders the daemon log line for one tool call. MCP calls made
// from inside opencode's `execute` are otherwise invisible (logged as plain
// `execute`), so name them as countable `mcp=<server>.<tool>` tokens.
func toolUseLogLine(n int32, tool string, input map[string]any) string {
	line := fmt.Sprintf("tool #%d: %s", n, tool)
	if tool != "execute" {
		return line
	}
	if names := opencodeMCPNamesInCommand(executeCodeFromInput(input)); len(names) > 0 {
		line += " mcp=" + strings.Join(names, ",")
	}
	return line
}
