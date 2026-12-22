// Package dshhub reads task transcripts from a central DSH session hub.
//
// A dsh-runtime task on a worker machine does not share a filesystem with the
// Multica backend. The hub is the single DSH 0.3.0 server that owns the
// session store; this client reads the same event shape the local store reader
// returns so transcripts and memory reports render unchanged.
package dshhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/dshsession"
)

// ErrNoSession reports that the hub holds no transcript for the requested
// session. Callers treat it as "unavailable" and keep their existing fallback.
var ErrNoSession = errors.New("dsh session hub has no transcript for this session")

// maxTranscriptBytes bounds a single hub read. A session log is an append-only
// event stream; this cap keeps a misbehaving or oversized response from being
// buffered without limit. It applies to the combined result across all pages.
const maxTranscriptBytes = 32 << 20

// transcriptPageLimit is the largest page size the hub accepts. Paging with the
// maximum keeps the number of round trips to a minimum.
const transcriptPageLimit = 2000

const requestTimeout = 10 * time.Second

// Client reads transcripts from one DSH session hub.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New builds a client for baseURL. An empty baseURL yields a disabled client.
func New(baseURL, token string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil
	}
	return &Client{
		baseURL: baseURL,
		token:   strings.TrimSpace(token),
		http:    &http.Client{Timeout: requestTimeout},
	}
}

// ReadTranscript returns the hub's events for sessionID. The hub pages its
// event list (default 500, max 2000 per request) with no total or cursor, so
// this client loops offset/limit until a page returns fewer than a full page.
// A 404 maps to ErrNoSession so callers can fall back without inspecting
// status codes.
func (c *Client) ReadTranscript(ctx context.Context, sessionID string) ([]dshsession.Event, error) {
	if c == nil || c.baseURL == "" {
		return nil, fmt.Errorf("%w: no hub configured", ErrNoSession)
	}
	if !dshsession.ValidateSessionID(sessionID) {
		return nil, fmt.Errorf("%w: invalid session id %q", ErrNoSession, sessionID)
	}

	var all []dshsession.Event
	remaining := maxTranscriptBytes
	offset := 0
	first := true

	for {
		endpoint, err := url.Parse(c.baseURL + "/multica/session-hub/sessions/" + url.PathEscape(sessionID) + "/events")
		if err != nil {
			return nil, fmt.Errorf("build dsh hub transcript request: %w", err)
		}
		q := endpoint.Query()
		q.Set("offset", strconv.Itoa(offset))
		q.Set("limit", strconv.Itoa(transcriptPageLimit))
		endpoint.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("build dsh hub transcript request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("read dsh hub transcript: %w", err)
		}

		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusNotFound:
			resp.Body.Close()
			return nil, ErrNoSession
		default:
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
			resp.Body.Close()
			return nil, fmt.Errorf("read dsh hub transcript: unexpected status %d", resp.StatusCode)
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(remaining)+1))
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read dsh hub transcript: %w", err)
		}
		if len(body) > remaining {
			return nil, fmt.Errorf("read dsh hub transcript: response exceeds %d bytes", maxTranscriptBytes)
		}
		remaining -= len(body)

		var payload struct {
			SessionID string             `json:"session_id"`
			Events    []dshsession.Event `json:"events"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode dsh hub transcript: %w", err)
		}

		if payload.Events == nil {
			if first && len(all) == 0 {
				return nil, ErrNoSession
			}
			// Treat a missing events field as an empty page to terminate.
			payload.Events = nil
		}

		if payload.Events != nil {
			all = append(all, payload.Events...)
		}

		first = false

		got := len(payload.Events)
		if got < transcriptPageLimit {
			break
		}
		offset += got
	}

	if len(all) == 0 {
		return nil, ErrNoSession
	}
	return all, nil
}
