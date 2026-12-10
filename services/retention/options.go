package retention

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultInterval  = time.Hour
	defaultBatchSize = 1000
)

// Options controls one pruning run.
//
// Interval is the ticker period configured by the caller; a zero Interval
// disables pruning entirely. BatchSize bounds one delete statement. DryRun
// counts candidates without deleting anything.
type Options struct {
	Interval  time.Duration
	BatchSize int
	DryRun    bool
}

// ParseOptions reads the retention settings from getenv (normally
// os.Getenv). Supported variables:
//
//	RETENTION_INTERVAL    ticker period, default 1h, 0 disables pruning
//	RETENTION_BATCH_SIZE  rows per delete batch, default 1000, must be > 0
//	RETENTION_DRY_RUN     count without deleting, default false
//
// Invalid values are an error: a misconfigured pruner fails at boot instead
// of silently deleting with the wrong bounds.
func ParseOptions(getenv func(string) string) (Options, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	opts := Options{Interval: defaultInterval, BatchSize: defaultBatchSize}

	if v := strings.TrimSpace(getenv("RETENTION_INTERVAL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Options{}, fmt.Errorf("retention: RETENTION_INTERVAL: %w", err)
		}
		if d < 0 {
			return Options{}, fmt.Errorf("retention: RETENTION_INTERVAL must not be negative: %q", v)
		}
		opts.Interval = d
	}

	if v := strings.TrimSpace(getenv("RETENTION_BATCH_SIZE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return Options{}, fmt.Errorf("retention: RETENTION_BATCH_SIZE: %w", err)
		}
		if n <= 0 {
			return Options{}, fmt.Errorf("retention: RETENTION_BATCH_SIZE must be positive: %q", v)
		}
		opts.BatchSize = n
	}

	if v := strings.TrimSpace(getenv("RETENTION_DRY_RUN")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Options{}, fmt.Errorf("retention: RETENTION_DRY_RUN: %w", err)
		}
		opts.DryRun = b
	}

	return opts, nil
}
