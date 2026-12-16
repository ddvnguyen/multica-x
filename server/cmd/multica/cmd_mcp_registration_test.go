package main

import "testing"

// mcpCmd once had its GroupID set but was never added to rootCmd, so the
// built CLI answered `unknown command "mcp" for "multica"`. M-949 restored
// the registration; pin both the AddCommand and the GroupID assignment.
func TestMCPCommandIsRegisteredOnRoot(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"mcp"})
	if err != nil {
		t.Fatalf("find mcp on rootCmd: %v", err)
	}
	if cmd != mcpCmd {
		t.Fatalf("resolved command = %q (pointer %p), want mcpCmd (%p)", cmd.Name(), cmd, mcpCmd)
	}
	if mcpCmd.GroupID != groupRuntime {
		t.Fatalf("mcpCmd.GroupID = %q, want %q", mcpCmd.GroupID, groupRuntime)
	}
}
