package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
)

// TaskInsightsResponse is the top-level payload returned by GET /api/tasks/{taskId}/insights.
//
// fidelity reports which tier backs the numbers: "tier2_step_usage" when the
// daemon posted per-step telemetry for this task, "tier1_estimated" when the
// client must fall back to receipt + stream estimation.
type TaskInsightsResponse struct {
	Fidelity      string              `json:"fidelity"`
	Telemetry     []TelemetryEntry    `json:"telemetry"`
	Summary       TaskInsightsSummary `json:"summary"`
	Receipt       json.RawMessage     `json:"receipt,omitempty"`
	Usage         []TaskUsageData     `json:"usage,omitempty"`
	MemorySummary json.RawMessage     `json:"memory_summary,omitempty"`
}

// TelemetryEntry is one telemetry row serialised for the client.
type TelemetryEntry struct {
	Seq              int32           `json:"seq"`
	StepIndex        int32           `json:"step_index"`
	EventKind        string          `json:"event_kind"`
	Model            string          `json:"model"`
	InputTokens      int64           `json:"input_tokens"`
	OutputTokens     int64           `json:"output_tokens"`
	CacheReadTokens  int64           `json:"cache_read_tokens"`
	CacheWriteTokens int64           `json:"cache_write_tokens"`
	ContextTokens    int64           `json:"context_tokens"`
	DurationMs       int64           `json:"duration_ms"`
	Metadata         json.RawMessage `json:"metadata"`
}

// TaskInsightsSummary aggregates the telemetry rows into a single overview.
type TaskInsightsSummary struct {
	TotalSteps            int      `json:"total_steps"`
	TotalInputTokens      int64    `json:"total_input_tokens"`
	TotalOutputTokens     int64    `json:"total_output_tokens"`
	TotalCacheReadTokens  int64    `json:"total_cache_read_tokens"`
	TotalCacheWriteTokens int64    `json:"total_cache_write_tokens"`
	MaxContextTokens      int64    `json:"max_context_tokens"`
	ModelsUsed            []string `json:"models_used"`
	CompactionCount       int      `json:"compaction_count"`
}

// GetTaskInsights returns telemetry rows and a computed summary for a task,
// plus the context receipt, the run's usage slices, and the MOCT memory block
// summary the Trajectory and Context tabs anchor to when telemetry exists.
// Access is gated by loadTaskForUser (workspace membership, project visibility).
func (h *Handler) GetTaskInsights(w http.ResponseWriter, r *http.Request) {
	task, ok := h.loadTaskForUser(w, r)
	if !ok {
		return
	}

	rows, err := h.Queries.ListTaskStepTelemetry(r.Context(), task.ID)
	if err != nil {
		slog.Warn("list task step telemetry failed", "task_id", uuidToString(task.ID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load insights")
		return
	}

	// Build the telemetry list and compute the summary in one pass.
	entries := make([]TelemetryEntry, 0, len(rows))
	summary := TaskInsightsSummary{
		TotalSteps: len(rows),
		ModelsUsed: []string{},
	}
	modelSeen := map[string]bool{}

	for _, row := range rows {
		model := ""
		if row.Model.Valid {
			model = row.Model.String
		}

		// Decode metadata; emit empty object when absent or unparseable.
		var metadata json.RawMessage
		if len(row.Metadata) > 0 {
			metadata = json.RawMessage(row.Metadata)
		} else {
			metadata = json.RawMessage("{}")
		}

		durationMs := int64(0)
		if row.DurationMs.Valid {
			durationMs = row.DurationMs.Int64
		}

		entries = append(entries, TelemetryEntry{
			Seq:              row.Seq,
			StepIndex:        row.StepIndex,
			EventKind:        row.EventKind,
			Model:            model,
			InputTokens:      row.InputTokens,
			OutputTokens:     row.OutputTokens,
			CacheReadTokens:  row.CacheReadTokens,
			CacheWriteTokens: row.CacheWriteTokens,
			ContextTokens:    row.ContextTokens,
			DurationMs:       durationMs,
			Metadata:         metadata,
		})

		// Accumulate summary fields.
		summary.TotalInputTokens += row.InputTokens
		summary.TotalOutputTokens += row.OutputTokens
		summary.TotalCacheReadTokens += row.CacheReadTokens
		summary.TotalCacheWriteTokens += row.CacheWriteTokens
		if row.ContextTokens > summary.MaxContextTokens {
			summary.MaxContextTokens = row.ContextTokens
		}

		// Track distinct models (skip empty strings).
		if model != "" && !modelSeen[model] {
			modelSeen[model] = true
			summary.ModelsUsed = append(summary.ModelsUsed, model)
		}

		// Count compaction events.
		if row.EventKind == "compaction" {
			summary.CompactionCount++
		}
	}

	fidelity := "tier1_estimated"
	if len(entries) > 0 {
		fidelity = "tier2_step_usage"
	}

	// Context receipt: same stored shape GetTaskContextReceipt returns, or
	// null when the run never reported one.
	var receipt json.RawMessage
	if row, err := h.Queries.GetTaskContextReceipt(r.Context(), task.ID); err == nil {
		receipt = json.RawMessage(row.Receipt)
	} else if !isNotFound(err) {
		slog.Warn("load task context receipt for insights failed", "task_id", uuidToString(task.ID), "error", err)
	}

	// Run usage slices, same shape the run-history endpoints hydrate.
	var usage []TaskUsageData
	if usageRows, err := h.Queries.ListTaskUsageByIDs(r.Context(), []pgtype.UUID{task.ID}); err == nil {
		for _, row := range usageRows {
			var cost *int64
			if row.CostUsdTicks.Valid {
				value := row.CostUsdTicks.Int64
				cost = &value
			}
			var credits *int64
			if row.CreditsMicros.Valid {
				value := row.CreditsMicros.Int64
				credits = &value
			}
			usage = append(usage, TaskUsageData{
				Provider:         row.Provider,
				Model:            row.Model,
				InputTokens:      row.InputTokens,
				OutputTokens:     row.OutputTokens,
				CacheReadTokens:  row.CacheReadTokens,
				CacheWriteTokens: row.CacheWriteTokens,
				CostUsdTicks:     cost,
				CreditsMicros:    credits,
			})
		}
	} else {
		slog.Warn("load task usage for insights failed", "task_id", uuidToString(task.ID), "error", err)
	}
	writeJSON(w, http.StatusOK, TaskInsightsResponse{
		Fidelity:      fidelity,
		Telemetry:     entries,
		Summary:       summary,
		Receipt:       receipt,
		Usage:         usage,
		MemorySummary: memoryReportPart(task.Result),
	})
}
