package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var taskCmd = &cobra.Command{
	Use:   "task",
	Short: "Work with the current task lease",
}

var (
	taskExtendNonce  string
	taskExtendReason string
)

var taskExtendCmd = &cobra.Command{
	Use:   "extend",
	Short: "Extend the current run's time lease",
	RunE:  runTaskExtend,
}

func init() {
	taskExtendCmd.Flags().StringVar(&taskExtendNonce, "nonce", "", "nonce from the time-up notice")
	taskExtendCmd.Flags().StringVar(&taskExtendReason, "reason", "", "progress and next step")
	taskCmd.AddCommand(taskExtendCmd)
	// Registered here rather than in main.go to keep the fork out of upstream files.
	taskCmd.GroupID = groupCore
	rootCmd.AddCommand(taskCmd)
}

func runTaskExtend(cmd *cobra.Command, _ []string) error {
	daemonPort := os.Getenv("MULTICA_DAEMON_PORT")
	if daemonPort == "" {
		return fmt.Errorf("MULTICA_DAEMON_PORT not set (this command is intended to be run by an agent inside a daemon task)")
	}
	taskToken := os.Getenv("MULTICA_TOKEN")
	if taskToken == "" {
		return fmt.Errorf("MULTICA_TOKEN not set")
	}
	if taskExtendNonce == "" {
		return fmt.Errorf("--nonce is required")
	}
	if taskExtendReason == "" {
		return fmt.Errorf("--reason is required")
	}

	body, _ := json.Marshal(map[string]string{
		"nonce":  taskExtendNonce,
		"reason": taskExtendReason,
	})
	client := &http.Client{}
	url := fmt.Sprintf("http://127.0.0.1:%s/task/extend", daemonPort)
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+taskToken)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connect to daemon: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("extend failed: %s", string(respBody))
	}
	fmt.Println("lease extended")
	return nil
}
