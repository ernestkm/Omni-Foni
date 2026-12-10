package retention

import (
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestParseOptionsDefaults(t *testing.T) {
	opts, err := ParseOptions(env(nil))
	if err != nil {
		t.Fatalf("ParseOptions: %v", err)
	}
	want := Options{Interval: time.Hour, BatchSize: 1000, DryRun: false}
	if opts != want {
		t.Fatalf("ParseOptions defaults = %+v, want %+v", opts, want)
	}
}

func TestParseOptionsValues(t *testing.T) {
	opts, err := ParseOptions(env(map[string]string{
		"RETENTION_INTERVAL":   "15m",
		"RETENTION_BATCH_SIZE": "50",
		"RETENTION_DRY_RUN":    "true",
	}))
	if err != nil {
		t.Fatalf("ParseOptions: %v", err)
	}
	want := Options{Interval: 15 * time.Minute, BatchSize: 50, DryRun: true}
	if opts != want {
		t.Fatalf("ParseOptions = %+v, want %+v", opts, want)
	}
}

func TestParseOptionsZeroIntervalDisables(t *testing.T) {
	opts, err := ParseOptions(env(map[string]string{"RETENTION_INTERVAL": "0"}))
	if err != nil {
		t.Fatalf("ParseOptions: %v", err)
	}
	if opts.Interval != 0 {
		t.Fatalf("Interval = %v, want 0", opts.Interval)
	}
}

func TestParseOptionsInvalidValues(t *testing.T) {
	cases := map[string]map[string]string{
		"bad interval":        {"RETENTION_INTERVAL": "soon"},
		"negative interval":   {"RETENTION_INTERVAL": "-1h"},
		"zero batch":          {"RETENTION_BATCH_SIZE": "0"},
		"negative batch":      {"RETENTION_BATCH_SIZE": "-5"},
		"non-numeric batch":   {"RETENTION_BATCH_SIZE": "many"},
		"bad dry-run boolean": {"RETENTION_DRY_RUN": "maybe"},
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseOptions(env(values)); err == nil {
				t.Fatalf("ParseOptions(%v) succeeded, want error", values)
			}
		})
	}
}

func TestParseOptionsNilGetenvUsesProcessEnv(t *testing.T) {
	t.Setenv("RETENTION_BATCH_SIZE", "7")
	opts, err := ParseOptions(nil)
	if err != nil {
		t.Fatalf("ParseOptions: %v", err)
	}
	if opts.BatchSize != 7 {
		t.Fatalf("BatchSize = %d, want 7", opts.BatchSize)
	}
}
