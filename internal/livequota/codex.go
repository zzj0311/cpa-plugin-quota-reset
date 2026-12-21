package livequota

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultUsedPercentThreshold is the max used_percent still treated as recovered.
// Values at or above this threshold are treated as not recovered (avoids false positives).
const DefaultUsedPercentThreshold = 95

// CodexProbeResult is the sanitized outcome of a live wham/usage probe.
type CodexProbeResult struct {
	Recovered            bool
	PrimaryUsedPercent   *float64
	SecondaryUsedPercent *float64
	Allowed              *bool
	LimitReached         *bool
	FiveHourResetAt      time.Time
	FiveHourUsedPercent  *float64
}

type codexUsageBody struct {
	RateLimit *codexRateLimit `json:"rate_limit"`
}

type codexRateLimit struct {
	Allowed         *bool        `json:"allowed"`
	LimitReached    *bool        `json:"limit_reached"`
	PrimaryWindow   *codexWindow `json:"primary_window"`
	SecondaryWindow *codexWindow `json:"secondary_window"`
}

type codexWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds *int64   `json:"limit_window_seconds"`
	ResetAt            any      `json:"reset_at"`
	ResetAfterSeconds  *int64   `json:"reset_after_seconds"`
}

const fiveHourWindowSeconds = 5 * 60 * 60
const threeHourWindowSeconds = 3 * 60 * 60

// EvaluateCodexUsage parses a chatgpt.com /backend-api/wham/usage JSON body.
// recovered requires:
//   - rate_limit present
//   - allowed != false and limit_reached != true when those fields exist
//   - every present primary/secondary used_percent < threshold
func EvaluateCodexUsage(body []byte, threshold float64) (CodexProbeResult, error) {
	if threshold <= 0 {
		threshold = DefaultUsedPercentThreshold
	}
	var parsed codexUsageBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return CodexProbeResult{}, fmt.Errorf("codex usage json: %w", err)
	}
	if parsed.RateLimit == nil {
		return CodexProbeResult{}, fmt.Errorf("codex usage missing rate_limit")
	}
	rl := parsed.RateLimit
	out := CodexProbeResult{
		Allowed:      rl.Allowed,
		LimitReached: rl.LimitReached,
	}
	if rl.PrimaryWindow != nil {
		out.PrimaryUsedPercent = rl.PrimaryWindow.UsedPercent
	}
	if rl.SecondaryWindow != nil {
		out.SecondaryUsedPercent = rl.SecondaryWindow.UsedPercent
	}
	if window, ok := fiveHourWindow(rl.PrimaryWindow, rl.SecondaryWindow); ok {
		out.FiveHourUsedPercent = window.UsedPercent
		if resetAt, parsed := parseCodexResetAt(window.ResetAt); parsed {
			out.FiveHourResetAt = resetAt
		}
	}

	if rl.Allowed != nil && !*rl.Allowed {
		out.Recovered = false
		return out, nil
	}
	if rl.LimitReached != nil && *rl.LimitReached {
		out.Recovered = false
		return out, nil
	}

	sawWindow := false
	for _, pct := range []*float64{out.PrimaryUsedPercent, out.SecondaryUsedPercent} {
		if pct == nil {
			continue
		}
		sawWindow = true
		if *pct >= threshold {
			out.Recovered = false
			return out, nil
		}
	}
	if !sawWindow {
		return CodexProbeResult{}, fmt.Errorf("codex usage missing used_percent windows")
	}
	out.Recovered = true
	return out, nil
}

// NeedFiveHourPing reports whether a recovered 5h window still needs an activation ping.
func NeedFiveHourPing(probe CodexProbeResult, lastPingedResetAt time.Time) bool {
	if !probe.Recovered || probe.FiveHourResetAt.IsZero() {
		return false
	}
	if lastPingedResetAt.IsZero() {
		return true
	}
	return !probe.FiveHourResetAt.UTC().Equal(lastPingedResetAt.UTC())
}

func fiveHourWindow(windows ...*codexWindow) (*codexWindow, bool) {
	for _, window := range windows {
		if window == nil || window.LimitWindowSeconds == nil {
			continue
		}
		seconds := *window.LimitWindowSeconds
		if seconds == fiveHourWindowSeconds || seconds == threeHourWindowSeconds {
			return window, true
		}
	}
	return nil, false
}

func parseCodexResetAt(raw any) (time.Time, bool) {
	switch value := raw.(type) {
	case nil:
		return time.Time{}, false
	case float64:
		return unixResetAt(int64(value))
	case json.Number:
		integer, err := value.Int64()
		if err != nil {
			return time.Time{}, false
		}
		return unixResetAt(integer)
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return time.Time{}, false
		}
		if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
			return parsed.UTC(), true
		}
		if integer, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return unixResetAt(integer)
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

func unixResetAt(value int64) (time.Time, bool) {
	if value <= 0 {
		return time.Time{}, false
	}
	if value > 1e12 {
		return time.UnixMilli(value).UTC(), true
	}
	return time.Unix(value, 0).UTC(), true
}

// ShouldClearLocalCooldown decides whether to call reset-quota after a live probe.
func ShouldClearLocalCooldown(recovered, localBlock, wakeSucceeded bool) bool {
	if !recovered {
		return false
	}
	return localBlock || wakeSucceeded
}
