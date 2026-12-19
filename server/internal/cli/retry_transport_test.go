package cli

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeRoundTripper struct {
	calls int
	fn    func(call int, req *http.Request) (*http.Response, error)
}

func (f *fakeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	return f.fn(f.calls, req)
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newTestTransport(base http.RoundTripper) *retryTransport {
	return &retryTransport{base: base, maxElapsed: 5 * time.Second}
}

// A POST whose response is dropped after the server may have committed the
// write must be sent exactly once -- replaying it would duplicate the write
// (double comment, issue or assign).
func TestRetryTransport_PostDroppedResponseSentOnce(t *testing.T) {
	base := &fakeRoundTripper{fn: func(call int, req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: req.URL.String(), Err: io.ErrUnexpectedEOF}
	}}
	req, err := http.NewRequest(http.MethodPost, "http://example.test/api/issues", strings.NewReader(`{"title":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newTestTransport(base).RoundTrip(req)
	if resp != nil {
		t.Fatalf("resp = %v, want nil", resp)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want ErrUnexpectedEOF", err)
	}
	if base.calls != 1 {
		t.Fatalf("base calls = %d, want 1 (no replay of a possibly-committed POST)", base.calls)
	}
}

// A dial refusal proves the request never reached the server, so even a POST
// is retried and succeeds once the backend is back.
func TestRetryTransport_PostDialRefusedThenSuccess(t *testing.T) {
	base := &fakeRoundTripper{fn: func(call int, req *http.Request) (*http.Response, error) {
		if call == 1 {
			dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
			return nil, &url.Error{Op: "Post", URL: req.URL.String(), Err: dialErr}
		}
		return testResponse(http.StatusOK, "ok"), nil
	}}
	req, err := http.NewRequest(http.MethodPost, "http://example.test/api/issues", strings.NewReader(`{"title":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newTestTransport(base).RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip err = %v, want nil after dial retry", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("resp = %d %q, want 200 ok", resp.StatusCode, body)
	}
	if base.calls != 2 {
		t.Fatalf("base calls = %d, want 2 (dial refusal then success)", base.calls)
	}
}

// GET retries a 502 even when it carries a proxy error body.
func TestRetryTransport_Get502WithProxyBodyThen200(t *testing.T) {
	base := &fakeRoundTripper{fn: func(call int, req *http.Request) (*http.Response, error) {
		if call == 1 {
			return testResponse(http.StatusBadGateway, "<html>502 Bad Gateway (proxy)</html>"), nil
		}
		return testResponse(http.StatusOK, "ok"), nil
	}}
	req, err := http.NewRequest(http.MethodGet, "http://example.test/api/issues", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newTestTransport(base).RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip err = %v, want nil after 502 retry", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("resp = %d %q, want 200 ok", resp.StatusCode, body)
	}
	if base.calls != 2 {
		t.Fatalf("base calls = %d, want 2 (502 then 200)", base.calls)
	}
}

// A 502 on a POST is returned untouched -- never replayed, even when empty.
func TestRetryTransport_Post502NotRetried(t *testing.T) {
	base := &fakeRoundTripper{fn: func(call int, req *http.Request) (*http.Response, error) {
		return testResponse(http.StatusBadGateway, ""), nil
	}}
	req, err := http.NewRequest(http.MethodPost, "http://example.test/api/issues", strings.NewReader(`{"title":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newTestTransport(base).RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip err = %v, want nil (502 returned as-is)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("resp status = %d, want 502", resp.StatusCode)
	}
	if base.calls != 1 {
		t.Fatalf("base calls = %d, want 1 (no replay of a POST 502)", base.calls)
	}
}

// GET also retries non-dial transport errors (e.g. a reset mid-response),
// which are safe to replay.
func TestRetryTransport_GetDroppedResponseRetried(t *testing.T) {
	base := &fakeRoundTripper{fn: func(call int, req *http.Request) (*http.Response, error) {
		if call == 1 {
			return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: io.ErrUnexpectedEOF}
		}
		return testResponse(http.StatusOK, "ok"), nil
	}}
	req, err := http.NewRequest(http.MethodGet, "http://example.test/api/issues", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newTestTransport(base).RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip err = %v, want nil after retry", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp status = %d, want 200", resp.StatusCode)
	}
	if base.calls != 2 {
		t.Fatalf("base calls = %d, want 2", base.calls)
	}
}

// Regression (PR #613 CI): a GET against a constant 502 with a short caller
// deadline (like the setup health probe's 2s timeout) must return the last
// 502 response with a nil error once no backoff fits before the deadline --
// never response+ctx.Err(), which http.Client would drop and misreport as
// unreachable.
func TestRetryTransport_Get502ReturnsLastResponseAtDeadline(t *testing.T) {
	base := &fakeRoundTripper{fn: func(call int, req *http.Request) (*http.Response, error) {
		return testResponse(http.StatusBadGateway, "bad gateway"), nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newTestTransport(base).RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip err = %v, want nil (last 502 returned at deadline)", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway || string(body) != "bad gateway" {
		t.Fatalf("resp = %d %q, want 502 bad gateway", resp.StatusCode, body)
	}
	if base.calls != 1 {
		t.Fatalf("base calls = %d, want 1 (no backoff fits before the deadline)", base.calls)
	}
}
