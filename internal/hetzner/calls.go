package hetzner

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/aenix-io/go-robotlb/internal/ratelimit"
)

const (
	retries    = 2
	firstRetry = time.Second
	// perPage is the most the API lists at once. A lookup by name only
	// tells none, one and several apart, so the first page is enough.
	perPage = 50
)

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return errors.Wrap(ctx.Err(), "failed to wait before a retry")
	case <-timer.C:
		return nil
	}
}

// call runs request and retries it after 1s and 2s while it fails with a
// temporary error. A rate limited request is never retried. The error says
// "failed to " and what.
func (c *Client) call(ctx context.Context, what string, request func() (*hcloud.Response, error)) error {
	for attempt := 0; ; attempt++ {
		resp, err := request()
		if err == nil {
			return nil
		}

		status := statusOf(err)
		if resp != nil && resp.Response != nil {
			status = resp.StatusCode
		}

		limited := c.rateLimited(err, status)
		if limited != nil {
			return errors.Wrapf(limited, "failed to %s", what)
		}

		if attempt == retries || !temporary(err, status) {
			return errors.Wrapf(err, "failed to %s", what)
		}

		err = c.clock.Sleep(ctx, firstRetry<<attempt)
		if err != nil {
			return errors.Wrapf(err, "failed to %s", what)
		}
	}
}

// fetch runs request through call and returns what it returned.
func fetch[T any](ctx context.Context, c *Client, what string, request func() (T, *hcloud.Response, error)) (T, error) {
	var value T

	err := c.call(ctx, what, func() (*hcloud.Response, error) {
		var (
			resp *hcloud.Response
			err  error
		)

		value, resp, err = request()

		return resp, err
	})

	return value, err
}

// act runs an action request through call and waits for the action.
func (c *Client) act(ctx context.Context, what string, request func() (*hcloud.Action, *hcloud.Response, error)) error {
	action, err := fetch(ctx, c, what, request)
	if err != nil {
		return err
	}

	return c.wait(ctx, what, action)
}

// wait polls action until it is done; a failed poll is retried as call
// retries any request.
func (c *Client) wait(ctx context.Context, what string, action *hcloud.Action) error {
	return c.call(ctx, what, func() (*hcloud.Response, error) {
		return nil, errors.WithStack(c.api.Action.WaitFor(ctx, action))
	})
}

// rateLimited returns an ErrRateLimited error when err comes from the rate
// limit: a request the gate refused, or the 429 that closed it.
func (c *Client) rateLimited(err error, status int) error {
	var closed *ratelimit.ClosedError
	if errors.As(err, &closed) {
		return NewRateLimitedError(closed.Remaining)
	}

	if status == http.StatusTooManyRequests || hcloud.IsError(err, hcloud.ErrorCodeRateLimitExceeded) {
		return NewRateLimitedError(c.gate.Remaining())
	}

	return nil
}

func temporary(err error, status int) bool {
	return status >= http.StatusInternalServerError ||
		hcloud.IsError(err, hcloud.ErrorCodeLocked, hcloud.ErrorCodeConflict, hcloud.ErrorCodeRobotUnavailable)
}

// rejected reports whether err, as call returns it, is Hetzner's answer
// for good: an API error that is not temporary. call has already turned a
// rate limit answer into an ErrRateLimited error without an API error.
func rejected(err error) bool {
	var apiErr hcloud.Error

	return errors.As(err, &apiErr) && !temporary(err, statusOf(err))
}

func statusOf(err error) int {
	var apiErr hcloud.Error
	if errors.As(err, &apiErr) && apiErr.Response() != nil && apiErr.Response().Response != nil {
		return apiErr.Response().StatusCode
	}

	// hcloud-go reports an answer without the API's JSON error as
	// ErrStatusCode followed by the status, and keeps the response only
	// where the request returns it.
	if errors.Is(err, hcloud.ErrStatusCode) {
		text := err.Error()

		status, convErr := strconv.Atoi(text[strings.LastIndex(text, " ")+1:])
		if convErr == nil {
			return status
		}
	}

	return 0
}

func quote(name string) string {
	return strconv.Quote(name)
}
