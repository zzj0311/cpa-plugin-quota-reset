package livequota

import (
	"testing"
	"time"
)

func TestCodexRecovered_BothUnderThreshold(t *testing.T) {
	body := []byte(`{
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {"used_percent": 90, "limit_window_seconds": 18000},
			"secondary_window": {"used_percent": 68, "limit_window_seconds": 604800}
		}
	}`)
	got, err := EvaluateCodexUsage(body, 95)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !got.Recovered {
		t.Fatalf("expected recovered, got %+v", got)
	}
}

func TestCodexRecovered_SecondaryAtOrAboveThreshold(t *testing.T) {
	body := []byte(`{
		"rate_limit": {
			"primary_window": {"used_percent": 10},
			"secondary_window": {"used_percent": 95}
		}
	}`)
	got, err := EvaluateCodexUsage(body, 95)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got.Recovered {
		t.Fatalf("expected not recovered at 95%%, got %+v", got)
	}
}

func TestCodexRecovered_AllowedFalseWins(t *testing.T) {
	body := []byte(`{
		"rate_limit": {
			"allowed": false,
			"limit_reached": true,
			"primary_window": {"used_percent": 1},
			"secondary_window": {"used_percent": 1}
		}
	}`)
	got, err := EvaluateCodexUsage(body, 95)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got.Recovered {
		t.Fatalf("expected not recovered when allowed=false")
	}
}

func TestCodexRecovered_MissingSecondaryUsesPrimaryOnly(t *testing.T) {
	body := []byte(`{"rate_limit":{"primary_window":{"used_percent": 50}}}`)
	got, err := EvaluateCodexUsage(body, 95)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !got.Recovered {
		t.Fatalf("expected recovered with only primary under threshold")
	}
}

func TestCodexUsage_ParsesFiveHourResetAt(t *testing.T) {
	body := []byte(`{
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {
				"used_percent": 14,
				"limit_window_seconds": 18000,
				"reset_at": 1766300000,
				"reset_after_seconds": 3600
			},
			"secondary_window": {
				"used_percent": 34,
				"limit_window_seconds": 604800,
				"reset_at": 1766800000
			}
		}
	}`)
	got, err := EvaluateCodexUsage(body, 95)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !got.Recovered {
		t.Fatalf("expected recovered, got %+v", got)
	}
	if got.FiveHourResetAt.IsZero() {
		t.Fatal("expected 5h reset_at to be parsed")
	}
	if got.FiveHourResetAt.Unix() != 1766300000 {
		t.Fatalf("five hour reset_at = %d, want 1766300000", got.FiveHourResetAt.Unix())
	}
	if got.FiveHourUsedPercent == nil || *got.FiveHourUsedPercent != 14 {
		t.Fatalf("five hour used_percent = %v, want 14", got.FiveHourUsedPercent)
	}
}

func TestNeedFiveHourPing_NewResetAt(t *testing.T) {
	resetAt := time.Unix(1766300000, 0).UTC()
	probe := CodexProbeResult{Recovered: true, FiveHourResetAt: resetAt}
	if !NeedFiveHourPing(probe, time.Time{}) {
		t.Fatal("expected ping when 5h window has never been pinged")
	}
	if NeedFiveHourPing(probe, resetAt) {
		t.Fatal("expected skip when the same 5h reset_at was already pinged")
	}
	next := resetAt.Add(5 * time.Hour)
	probe.FiveHourResetAt = next
	if !NeedFiveHourPing(probe, resetAt) {
		t.Fatal("expected ping when a new 5h reset_at appears")
	}
}

func TestNeedFiveHourPing_SkipWhenNotRecovered(t *testing.T) {
	probe := CodexProbeResult{
		Recovered:       false,
		FiveHourResetAt: time.Unix(1766300000, 0).UTC(),
	}
	if NeedFiveHourPing(probe, time.Time{}) {
		t.Fatal("expected skip while live quota is not recovered")
	}
}

func TestShouldClearLocalCooldown(t *testing.T) {
	cases := []struct {
		name       string
		recovered  bool
		localBlock bool
		wakeOK     bool
		want       bool
	}{
		{"recovered+blocked", true, true, false, true},
		{"recovered+wake", true, false, true, true},
		{"recovered+neither", true, false, false, false},
		{"not_recovered+blocked", false, true, false, false},
		{"not_recovered+wake", false, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldClearLocalCooldown(tc.recovered, tc.localBlock, tc.wakeOK)
			if got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}
