package desktop

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	reportRetryAfterLimit = 24 * time.Hour
	reportAttemptTimeout  = 12 * time.Second
	startupReportBudget   = 90 * time.Second
)

var validReportReceipt = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// A valid long delay must stop a short-budget sender rather than become an
// immediate retry. Preserve the full delay up to a bound both clients accept.
func parseReportRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	limit := int(reportRetryAfterLimit / time.Second)
	seconds, numeric := 0, true
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			numeric = false
			break
		}
		seconds = min(limit, seconds*10+int(value[i]-'0'))
	}
	if numeric {
		return time.Duration(seconds) * time.Second
	}
	at, err := http.ParseTime(value)
	if err != nil || !at.After(now) {
		return 0
	}
	d := min(at.Sub(now), reportRetryAfterLimit)
	return ((d + time.Second - 1) / time.Second) * time.Second
}

type reportTransportError struct{ error }

func (e reportTransportError) Unwrap() error { return e.error }

func reportRetry(err error) (retryable bool, after time.Duration) {
	if errors.Is(err, context.Canceled) {
		return false, 0
	}
	var status reportHTTPError
	if errors.As(err, &status) {
		switch status.code {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return true, status.retryAfter
		case http.StatusBadGateway, http.StatusGatewayTimeout:
			return true, 0
		default:
			return false, 0
		}
	}
	// Only failures before receiving an HTTP response can qualify here.
	// An invalid or truncated receipt returned with success is permanent.
	var transport reportTransportError
	if !errors.As(err, &transport) {
		return false, 0
	}
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return false, 0
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) {
		return true, 0
	}
	for _, cause := range [...]error{
		context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF,
		syscall.ECONNABORTED, syscall.ECONNREFUSED, syscall.ECONNRESET,
		syscall.EPIPE, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ETIMEDOUT,
		// WinSock uses these distinct socket error values.
		syscall.Errno(10050), syscall.Errno(10051), syscall.Errno(10053), syscall.Errno(10054),
		syscall.Errno(10060), syscall.Errno(10061), syscall.Errno(10065),
	} {
		if errors.Is(err, cause) {
			return true, 0
		}
	}
	return false, 0
}

var errStartupReportRetryBudget = errors.New("startup diagnostics retry budget expired")

func waitReportRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Startup owns one worker with at most three attempts. The caller freezes
// the body and operation ID and rechecks scope inside every attempt.
func retryStartupReport(ctx context.Context, now func() time.Time, wait func(context.Context, time.Duration) error,
	attempt func(context.Context) (string, error), retry func(rateLimited bool)) (string, error) {
	limits := [...]time.Duration{time.Second, 5 * time.Second}
	deadline := now().Add(startupReportBudget)
	if parent, ok := ctx.Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			return "", errStartupReportRetryBudget
		}
		request, cancel := context.WithTimeout(ctx, min(reportAttemptTimeout, remaining))
		receipt, err := attempt(request)
		cancel()
		temporary, after := reportRetry(err)
		if receipt != "" || !temporary {
			return receipt, err
		}
		if i == len(limits) {
			return "", errStartupReportRetryBudget
		}
		delay := max(limits[i], after)
		if delay >= deadline.Sub(now()) {
			return "", errStartupReportRetryBudget
		}
		if err := wait(ctx, delay); err != nil {
			return "", err
		}
		var status reportHTTPError
		retry(errors.As(err, &status) && status.code == http.StatusTooManyRequests)
	}
}
