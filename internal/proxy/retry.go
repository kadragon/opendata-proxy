package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

// Only fixed, client-safe failures cross the retry boundary.
type upstreamFailure struct {
	status  int
	message string
}

var (
	badGateway     = &upstreamFailure{http.StatusBadGateway, "Unable to process request"}
	gatewayTimeout = &upstreamFailure{http.StatusGatewayTimeout, "Request timed out"}
	clientClosed   = &upstreamFailure{statusClientClosedRequest, "Request canceled by client"}
)

// Only cancellation of the inbound request counts as a client disconnect.
func contextFailure(err error) *upstreamFailure {
	if errors.Is(err, context.Canceled) {
		return clientClosed
	}
	return gatewayTimeout
}

// fetchWithRetry retries on network errors and 5xx responses. It also returns
// the number of attempts started.
func (u *Upstream) fetchWithRetry(baseReq *http.Request) (*http.Response, int, *upstreamFailure) {
	parent := baseReq.Context()
	var lastErr *upstreamFailure

	for attempt := 0; attempt <= maxRetries; attempt++ {
		var phase atomic.Value
		phase.Store("dial")
		trace := &httptrace.ClientTrace{
			TLSHandshakeStart:    func() { phase.Store("tls") },
			GotConn:              func(httptrace.GotConnInfo) { phase.Store("headers") },
			GotFirstResponseByte: func() { phase.Store("response") },
		}
		req := baseReq.Clone(httptrace.WithClientTrace(parent, trace))
		log := slog.With("target", safeTarget(req), "attempt", attempt+1)

		resp, err := u.client.Do(req)
		switch {
		case err != nil:
			log.Warn("upstream failure", "phase", phase.Load(), "err", failureReason(err))
			if parent.Err() != nil {
				return nil, attempt + 1, contextFailure(parent.Err())
			}
			lastErr = gatewayFailure(err)
		case resp.StatusCode == http.StatusSwitchingProtocols:
			// A switched connection is no longer a bounded HTTP response body.
			log.Warn("upstream failure", "phase", "upgrade", "status", resp.StatusCode)
			_ = resp.Body.Close()
			return nil, attempt + 1, badGateway
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			log.Warn("upstream failure", "phase", "redirect", "status", resp.StatusCode)
			_ = resp.Body.Close()
			return nil, attempt + 1, badGateway
		case resp.StatusCode < 500:
			if resp.StatusCode >= 400 {
				log.Warn("upstream failure", "phase", "response", "status", resp.StatusCode)
			}
			return resp, attempt + 1, nil
		default:
			log.Warn("upstream failure", "phase", "response", "status", resp.StatusCode)
			// Do not wait for an unbounded error body before retrying.
			_ = resp.Body.Close()
			lastErr = badGateway
		}

		if attempt < maxRetries {
			select {
			case <-time.After(u.backoff):
			case <-parent.Done():
				return nil, attempt + 1, contextFailure(parent.Err())
			}
		}
	}

	return nil, maxRetries + 1, lastErr
}

// Never stringify arbitrary transport errors: even a nested error may
// include the request URL, a response header, or other sensitive text.
func failureReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case isTimeoutErr(err):
		return "timeout"
	default:
		if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
		return fmt.Sprintf("%T", err)
	}
}

func safeTarget(req *http.Request) string {
	return req.URL.Scheme + "://" + req.URL.Host + req.URL.Path
}

func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func gatewayFailure(err error) *upstreamFailure {
	if isTimeoutErr(err) {
		return gatewayTimeout
	}
	return badGateway
}
