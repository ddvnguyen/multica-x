package cli

import (
	"bytes"
	"io"
	"net/http"
	"time"
)

// retryTransport wraps an http.RoundTripper and retries transient failures
// (network errors such as ECONNREFUSED, and 502/503/504 responses) with
// bounded backoff up to roughly 20s total. This keeps agent CLI calls
// surviving short MMX backend restarts instead of failing on the first
// hiccup. Permanent 4xx responses and context cancellation are not retried.
type retryTransport struct {
	base       http.RoundTripper
	maxElapsed time.Duration
}

func newRetryTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &retryTransport{base: base, maxElapsed: 20 * time.Second}
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Buffer the request body so it can be replayed across attempts.
	var bodyBytes []byte
	if req.Body != nil && req.Body != http.NoBody {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		bodyBytes = b
		req.Body.Close()
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	start := time.Now()
	backoff := 200 * time.Millisecond
	for {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		clone := req.Clone(req.Context())
		if req.GetBody != nil {
			b, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			clone.Body = b
		}
		resp, err := t.base.RoundTrip(clone)
		if err != nil {
			// Network/transport error: retry until budget exhausted.
			if req.Context().Err() != nil {
				return nil, err
			}
			if time.Since(start) >= t.maxElapsed {
				return nil, err
			}
			sleep := backoff
			if time.Since(start)+sleep > t.maxElapsed {
				sleep = t.maxElapsed - time.Since(start)
			}
			if sleep <= 0 {
				return nil, err
			}
			timer := time.NewTimer(sleep)
			select {
			case <-timer.C:
			case <-req.Context().Done():
				timer.Stop()
				return nil, err
			}
			timer.Stop()
			backoff *= 2
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
			continue
		}

		// Read (and buffer) the response body so it can be restored on both
		// the success path and the retry path; otherwise a retried 5xx would
		// hand the caller a response with a closed/empty body.
		respBytes, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr != nil {
			resp.Body = io.NopCloser(bytes.NewReader(nil))
			return resp, rerr
		}

		// Only retry a 5xx when it looks like a transient infrastructure
		// response (empty body). Responses carrying an application-level or
		// proxy error body are propagated as-is so callers can surface the
		// server's own message (and short-context probes can observe the
		// status) instead of being retried into a context cancellation.
		if !isRetryableStatus(resp.StatusCode) || len(bytes.TrimSpace(respBytes)) != 0 {
			resp.Body = io.NopCloser(bytes.NewReader(respBytes))
			return resp, nil
		}

		// Retryable 5xx: retry until budget exhausted, then return the last
		// response with its body intact.
		if time.Since(start) >= t.maxElapsed {
			resp.Body = io.NopCloser(bytes.NewReader(respBytes))
			return resp, nil
		}
		sleep := backoff
		if time.Since(start)+sleep > t.maxElapsed {
			sleep = t.maxElapsed - time.Since(start)
		}
		if sleep <= 0 {
			resp.Body = io.NopCloser(bytes.NewReader(respBytes))
			return resp, nil
		}
		timer := time.NewTimer(sleep)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			resp.Body = io.NopCloser(bytes.NewReader(respBytes))
			return resp, req.Context().Err()
		}
		timer.Stop()
		backoff *= 2
		if backoff > 2*time.Second {
			backoff = 2 * time.Second
		}
	}
}

func isRetryableStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func init() {
	// M-916 S5: wrap the fork-owned DefaultTransport with bounded transient-error
	// retry without editing the upstream client.go (fork diff ratchet). The
	// original function value is captured first, then replaced.
	original := DefaultTransport
	DefaultTransport = func() http.RoundTripper {
		return newRetryTransport(original())
	}
}