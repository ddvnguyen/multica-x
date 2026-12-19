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
		if err == nil && !isRetryableStatus(resp.StatusCode) {
			return resp, nil
		}
		if resp != nil {
			resp.Body.Close()
		}
		if err != nil && req.Context().Err() != nil {
			return nil, err
		}
		if !isRetryableErr(err) && err != nil {
			// non-transient? treat network err as transient anyway per spec
		}
		if time.Since(start) >= t.maxElapsed {
			if err != nil {
				return nil, err
			}
			return resp, nil
		}
		sleep := backoff
		if time.Since(start)+sleep > t.maxElapsed {
			sleep = t.maxElapsed - time.Since(start)
		}
		if sleep <= 0 {
			if err != nil {
				return nil, err
			}
			return resp, nil
		}
		timer := time.NewTimer(sleep)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			if err != nil {
				return nil, err
			}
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

func isRetryableErr(err error) bool {
	return err != nil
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
