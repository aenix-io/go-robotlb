package hetzner

import "time"

// WithInstantPolls polls running actions without a pause between polls.
func WithInstantPolls() Option {
	return func(o *options) { o.pollBackoff = func(int) time.Duration { return 0 } }
}

// WithRequestTimeout bounds each request to timeout instead of the default.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(o *options) { o.requestTimeout = timeout }
}

// RequestTimeout returns the request timeout a Client built with opts uses.
func RequestTimeout(opts ...Option) time.Duration {
	return settingsOf(opts).requestTimeout
}
