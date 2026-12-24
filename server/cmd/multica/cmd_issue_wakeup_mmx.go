package main

import "github.com/multica-ai/multica/server/internal/cli"

// explainWakeupRefusal shows the server's sentence when a wakeup is refused
// because of the target agent: the generic 403 copy reads as a broken identity,
// while the server says which rule refused and what to do instead.
func explainWakeupRefusal(err error) error {
	if cli.ServerErrorCode(err) != "wakeup_agent_not_invocable" {
		return err
	}
	msg := cli.ServerMessage(err)
	if msg == "" {
		return err
	}
	return cli.WithUserMessage(msg, err)
}
