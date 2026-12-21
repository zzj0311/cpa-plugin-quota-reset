package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"quota-activation/internal/host"
	"quota-activation/internal/state"
)

func TestAutoScan_WakesOncePerRecoveredFiveHourWindow(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fiveHourReset := now.Add(4 * time.Hour)
	weeklyReset := now.Add(6 * 24 * time.Hour)
	fake := newScanFakeHost(now, 14, 34, fiveHourReset, weeklyReset, false)
	rt := startScanRuntime(t, fake, now)
	seedWeeklySuccess(t, rt, now, weeklyReset)

	rt.scanAutoCandidates(context.Background())
	if fake.wakeCount() != 1 {
		t.Fatalf("first recovered 5h window wake count = %d, want 1; history=%+v", fake.wakeCount(), rt.currentRunHistory())
	}
	history := rt.currentRunHistory()
	if len(history) == 0 || !strings.Contains(history[0].Message, "5小时额度已唤醒") {
		t.Fatalf("expected 5h success in history, got %+v", history)
	}

	advanceScanClock(rt, 61*time.Minute)
	rt.scanAutoCandidates(context.Background())
	if fake.wakeCount() != 1 {
		t.Fatalf("same 5h reset_at wake count = %d, want 1", fake.wakeCount())
	}

	nextReset := fiveHourReset.Add(5 * time.Hour)
	fake.setUsage(14, 34, nextReset, weeklyReset)
	advanceScanClock(rt, 61*time.Minute)
	rt.scanAutoCandidates(context.Background())
	if fake.wakeCount() != 2 {
		t.Fatalf("new 5h reset_at wake count = %d, want 2; history=%+v", fake.wakeCount(), rt.currentRunHistory())
	}
}

func TestAutoScan_SkipsWakeWhenFiveHourExhausted(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fake := newScanFakeHost(now, 96, 34, now.Add(2*time.Hour), now.Add(6*24*time.Hour), true)
	rt := startScanRuntime(t, fake, now)

	rt.scanAutoCandidates(context.Background())
	if fake.wakeCount() != 0 {
		t.Fatalf("exhausted 5h wake count = %d, want 0", fake.wakeCount())
	}
	if fake.resetCount() != 0 {
		t.Fatalf("exhausted 5h reset-quota count = %d, want 0", fake.resetCount())
	}
	history := rt.currentRunHistory()
	if len(history) == 0 || !strings.Contains(history[0].Message, "上游额度未恢复") {
		t.Fatalf("expected skip reason in history, got %+v", history)
	}
}

func TestAutoScan_BankedResetClearsCooldownWithoutNewFiveHourPing(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fiveHourReset := now.Add(4 * time.Hour)
	weeklyReset := now.Add(6 * 24 * time.Hour)
	fake := newScanFakeHost(now, 14, 34, fiveHourReset, weeklyReset, true)
	rt := startScanRuntime(t, fake, now)
	seedWeeklySuccess(t, rt, now, weeklyReset)
	seedFiveHourSuccess(t, rt, now, fiveHourReset)

	rt.scanAutoCandidates(context.Background())
	if fake.wakeCount() != 0 {
		t.Fatalf("already pinged 5h wake count = %d, want 0", fake.wakeCount())
	}
	if fake.resetCount() != 1 {
		t.Fatalf("banked reset-quota count = %d, want 1; history=%+v", fake.resetCount(), rt.currentRunHistory())
	}
}

func TestAutoScan_SurfacesResetQuotaFailureOnWeeklySkip(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fiveHourReset := now.Add(4 * time.Hour)
	weeklyReset := now.Add(6 * 24 * time.Hour)
	fake := newScanFakeHost(now, 14, 34, fiveHourReset, weeklyReset, true)
	fake.resetErr = fmt.Errorf("reset-quota boom")
	rt := startScanRuntime(t, fake, now)
	seedWeeklySuccess(t, rt, now, weeklyReset)
	seedFiveHourSuccess(t, rt, now, fiveHourReset)

	rt.scanAutoCandidates(context.Background())
	history := rt.currentRunHistory()
	if len(history) == 0 {
		t.Fatal("expected scan history")
	}
	if history[0].Failed == 0 {
		t.Fatalf("expected reset-quota failure to count as failed, got %+v", history[0])
	}
	if !strings.Contains(history[0].Message, "清除本地冷却失败") {
		t.Fatalf("expected clear failure in history message, got %+v", history[0])
	}
}

func TestFormatScanSummaryMessage_IncludesSkipReasons(t *testing.T) {
	msg := formatScanSummaryMessage(scanSummaryInput{
		Skipped:     1,
		SkipReasons: map[string]int{"额度周期已处理": 1},
	})
	if !strings.Contains(msg, "额度周期已处理") {
		t.Fatalf("scan summary message = %q, want skip reason", msg)
	}
}

type scanFakeHost struct {
	mu            sync.Mutex
	auth          host.AuthFile
	usageBody     []byte
	localBlock    bool
	wakes         int
	resets        int
	resetErr      error
	fiveHourUsed  float64
	weeklyUsed    float64
	fiveHourReset time.Time
	weeklyReset   time.Time
}

func newScanFakeHost(now time.Time, fiveHourUsed, weeklyUsed float64, fiveHourReset, weeklyReset time.Time, localBlock bool) *scanFakeHost {
	authJSON := []byte(`{"access_token":"tok","account_id":"acc-1","type":"codex"}`)
	fake := &scanFakeHost{
		auth: host.AuthFile{
			ID: "codex-user.json", Name: "codex-user.json", AuthIndex: "idx-1",
			Provider: "codex", Type: "codex", Data: authJSON,
		},
		localBlock: localBlock,
	}
	fake.setUsage(fiveHourUsed, weeklyUsed, fiveHourReset, weeklyReset)
	if localBlock {
		fake.auth.Unavailable = true
		fake.auth.Status = "unavailable"
	}
	_ = now
	return fake
}

func (f *scanFakeHost) setUsage(fiveHourUsed, weeklyUsed float64, fiveHourReset, weeklyReset time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fiveHourUsed = fiveHourUsed
	f.weeklyUsed = weeklyUsed
	f.fiveHourReset = fiveHourReset
	f.weeklyReset = weeklyReset
	f.usageBody = []byte(fmt.Sprintf(`{
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {"used_percent": %g, "limit_window_seconds": 18000, "reset_at": %d},
			"secondary_window": {"used_percent": %g, "limit_window_seconds": 604800, "reset_at": %d}
		}
	}`, fiveHourUsed, fiveHourReset.Unix(), weeklyUsed, weeklyReset.Unix()))
}

func (f *scanFakeHost) wakeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wakes
}

func (f *scanFakeHost) resetCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resets
}

func (f *scanFakeHost) ModelExecute(context.Context, host.ModelExecuteRequest) (host.ModelExecuteResponse, error) {
	return host.ModelExecuteResponse{}, fmt.Errorf("model execute unused")
}

func (f *scanFakeHost) HTTPDo(_ context.Context, request host.HTTPRequest) (host.HTTPResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.Contains(request.URL, "/backend-api/wham/usage"):
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: append([]byte(nil), f.usageBody...)}, nil
	case strings.Contains(request.URL, "/backend-api/codex/responses"):
		f.wakes++
		body := []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n")
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	case strings.Contains(request.URL, "/v0/management/reset-quota"):
		f.resets++
		if f.resetErr != nil {
			return host.HTTPResponse{}, f.resetErr
		}
		f.localBlock = false
		f.auth.Unavailable = false
		f.auth.Status = "active"
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"status":"ok"}`)}, nil
	default:
		return host.HTTPResponse{StatusCode: http.StatusNotFound, Body: []byte(request.URL)}, nil
	}
}

func (f *scanFakeHost) ListAuthFiles(context.Context) ([]host.AuthFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []host.AuthFile{f.auth}, nil
}

func (f *scanFakeHost) GetAuthFile(_ context.Context, key string) (host.AuthFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if key == f.auth.AuthIndex || key == f.auth.Name || key == f.auth.ID {
		return f.auth, nil
	}
	return host.AuthFile{}, fmt.Errorf("auth not found")
}

func (f *scanFakeHost) GetRuntimeAuthFile(_ context.Context, key string) (host.AuthFile, error) {
	return f.GetAuthFile(context.Background(), key)
}

func (f *scanFakeHost) SaveAuthFile(context.Context, string, []byte) error { return nil }

type scanClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *scanClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *scanClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func startScanRuntime(t *testing.T, fake *scanFakeHost, now time.Time) *Runtime {
	t.Helper()
	delay := time.Hour
	clock := &scanClock{now: now}
	rt := New(Options{
		Host:         fake,
		Now:          clock.Now,
		StartupDelay: &delay,
	})
	rt.now = clock.Now
	scanClocks[rt] = clock
	cfg := map[string]any{
		"auto_activate":               true,
		"scan_interval":               "60",
		"state_path":                  filepath.Join(t.TempDir(), "state.json"),
		"activation_models":           map[string]any{"codex": map[string]any{"models": "gpt-6-luna"}},
		"require_live_quota_for_auto": true,
		"clear_local_cooldown":        true,
		"management_key":              "mgmt-key",
		"management_loopback_url":     "http://127.0.0.1:8317/v0/management/reset-quota",
		"codex_usage_url":             "https://chatgpt.com/backend-api/wham/usage",
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Register(context.Background(), RegisterRequest{ConfigYAML: string(raw)}); err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = rt.Shutdown(context.Background()) })
	return rt
}

func seedWeeklySuccess(t *testing.T, rt *Runtime, now, resetAt time.Time) {
	t.Helper()
	rt.store.Upsert(state.Record{
		AuthID: "codex-user.json", Provider: "codex", Window: "weekly",
		CycleKey:   "codex-user.json:codex:weekly:" + resetAt.UTC().Format(time.RFC3339),
		ObservedAt: now.Add(-time.Hour), ResetAt: resetAt, LastResult: "success",
	})
}

func seedFiveHourSuccess(t *testing.T, rt *Runtime, now, resetAt time.Time) {
	t.Helper()
	rt.store.Upsert(state.Record{
		AuthID: "codex-user.json", Provider: "codex", Window: "5h",
		CycleKey:   "codex-user.json:codex:5h:" + resetAt.UTC().Format(time.RFC3339),
		ObservedAt: now.Add(-30 * time.Minute), ResetAt: resetAt, LastResult: "success",
	})
}

var scanClocks = map[*Runtime]*scanClock{}

func advanceScanClock(rt *Runtime, d time.Duration) {
	if clock := scanClocks[rt]; clock != nil {
		clock.Advance(d)
	}
}
