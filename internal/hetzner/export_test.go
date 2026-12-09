package hetzner

import "time"

// WithInstantPolls polls running actions without a pause between polls.
func WithInstantPolls() Option {
	return func(o *options) { o.pollBackoff = func(int) time.Duration { return 0 } }
}
