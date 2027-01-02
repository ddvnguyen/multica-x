package handler

import (
	"context"

	"github.com/multica-ai/multica/server/pkg/dshsession"
)

// dshTranscriptExternal reports whether dsh-owned transcripts live outside
// task_message. A configured hub is authoritative; the local store remains a
// compatibility path for deployments that have not moved to the hub yet.
func (h *Handler) dshTranscriptExternal() bool {
	return h.dshHub != nil || h.dshSessionStore != ""
}

// ReadDshEvents reads one dsh session's transcript from the hub or local store.
func (h *Handler) ReadDshEvents(ctx context.Context, sessionID, workDir string) ([]dshsession.Event, error) {
	return h.readDshEvents(ctx, sessionID, workDir)
}

// readDshEvents reads one dsh session's transcript. The hub is preferred so a
// worker machine needs no shared filesystem with this server; the legacy local
// store is a fallback while deployments roll out the hub. A successful hub
// read never touches the filesystem.
func (h *Handler) readDshEvents(ctx context.Context, sessionID, workDir string) ([]dshsession.Event, error) {
	if h.dshHub != nil {
		if events, err := h.dshHub.ReadTranscript(ctx, sessionID); err == nil {
			return events, nil
		}
	}
	if h.dshSessionStore == "" {
		return nil, dshsession.ErrNoSession
	}
	events, err := dshsession.ReadTranscript(h.dshSessionStore, "", sessionID)
	if err != nil && workDir != "" {
		events, err = dshsession.ReadTranscript(h.dshSessionStore, workDir, sessionID)
	}
	return events, err
}
