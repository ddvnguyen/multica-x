package cli

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// retryTransport wraps an http.RoundTripper and retries transient failures
// with bounded backoff up to roughly 20s total, so agent CLI calls survive
// short MMX backend restarts instead of failing on the first hiccup.
// Permanent 4xx responses and context cancellation are not retried.
//
// Retries must never duplicate a write the server may already have committed:
//   - GET/HEAD (no body semantics to duplicate) retry any transport error
//     and any 502/503/504 response, including proxy error bodies.
//   - Every other method retries only dial errors (net.OpError with
//     Op == "dial"), which prove the request never reached the server. A
//     dropped response (EOF/reset after the server committed the write) and
//     a 502/503/504 response are returned as-is, never replayed.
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
			if !canRetryTransportError(req.Method, err) {
				return nil, err
			}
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

		// Non-retryable statuses (including all 2xx/4xx) are returned untouched
		// so body-read errors (e.g. truncated responses) keep their original
		// classification path through wrapBodyRead.
		if !isRetryableStatus(resp.StatusCode) || !isSafeRetryMethod(req.Method) {
			return resp, nil
		}

		// Retryable 5xx on a safe method: read (and buffer) the body so the
		// last response can be returned intact once the budget is exhausted.
		// The body content does not matter -- a proxy error page is still a
		// transient infrastructure failure for GET/HEAD.
		respBytes, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr != nil {
			// Never return a response together with an error: http.Client
			// drops the response when err != nil, hiding a real 5xx.
			return nil, rerr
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
		// If the caller's deadline leaves no room for this backoff, stop
		// retrying now and return the last response intact. Sleeping into
		// the deadline and surfacing ctx.Err() alongside the response would
		// make http.Client drop it (e.g. the setup health probe reporting a
		// real 502 as "not reachable").
		if deadline, ok := req.Context().Deadline(); ok && time.Until(deadline) <= sleep {
			resp.Body = io.NopCloser(bytes.NewReader(respBytes))
			return resp, nil
		}
		timer := time.NewTimer(sleep)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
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

// isSafeRetryMethod reports whether replaying the request cannot duplicate
// an effectful write. Only GET and HEAD qualify.
func isSafeRetryMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

func isDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// canRetryTransportError gates transport-error retries by method: safe
// methods retry any transport error; all other methods retry only when the
// failure proves the request never left the client (a dial error).
func canRetryTransportError(method string, err error) bool {
	if isSafeRetryMethod(method) {
		return true
	}
	return isDialError(err)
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
