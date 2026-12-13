package execenv

import (
	"regexp"
	"testing"
)

// opencodeMCPNamesInCommand extracts MCP tool names from an opencode
// CodeMode "execute" command string. OpenCode CodeMode calls MCP tools as
// "await tools.<server>.<tool>({…})". This function returns the unique
// "<server>.<tool>" names found in the command, in first-seen order.
// This is a copy of the function in daemon package for testing purposes.
func opencodeMCPNamesInCommand(command string) []string {
	if command == "" {
		return nil
	}
	re := regexp.MustCompile(`tools\.(\w+)\.(\w+)\s*\(`)
	seen := make(map[string]struct{})
	var result []string
	for _, m := range re.FindAllStringSubmatch(command, -1) {
		name := m[1] + "." + m[2]
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			result = append(result, name)
		}
	}
	return result
}

func TestOpenCodeMCPNamesInCommand(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		expected []string
	}{
		{
			name:     "empty string returns nil",
			command:  "",
			expected: nil,
		},
		{
			name:     "single MCP call",
			command:  `await tools.multica.ask({question: "test"})`,
			expected: []string{"multica.ask"},
		},
		{
			name:     "multiple different MCP calls",
			command:  `await tools.multica.ask({question: "test"}); await tools.moct.memory_search({q: "foo"})`,
			expected: []string{"multica.ask", "moct.memory_search"},
		},
		{
			name:     "duplicate MCP calls are deduped",
			command:  `await tools.multica.ask({question: "test"}); await tools.multica.ask({question: "another"})`,
			expected: []string{"multica.ask"},
		},
		{
			name:     "no MCP calls in plain shell command",
			command:  `ls -la && cat README.md`,
			expected: nil,
		},
		{
			name:     "MCP call mixed with shell commands",
			command:  `echo "hello"; await tools.multica.plan({action: "create"}); echo "world"`,
			expected: []string{"multica.plan"},
		},
		{
			name:     "complex MCP calls with various servers",
			command:  `await tools.multica.ask({q: "1"}); await tools.moct.memory_note({title: "x"}); await tools.github.pr({id: "y"})`,
			expected: []string{"multica.ask", "moct.memory_note", "github.pr"},
		},
		{
			name:     "underscore in tool name",
			command:  `await tools.moct.memory_search({q: "test"})`,
			expected: []string{"moct.memory_search"},
		},
		{
			name:     "tool name with numbers",
			command:  `await tools.api2.call_v2({data: "x"})`,
			expected: []string{"api2.call_v2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := opencodeMCPNamesInCommand(tt.command)
			if len(got) != len(tt.expected) {
				t.Errorf("expected %d names, got %d: %v", len(tt.expected), len(got), got)
				return
			}
			for i, exp := range tt.expected {
				if got[i] != exp {
					t.Errorf("expected [%d] = %q, got %q", i, exp, got[i])
				}
			}
		})
	}
}