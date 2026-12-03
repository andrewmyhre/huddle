package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Local-model context window (IMM-2828).
//
// The Claude SDK does not know a local model, so it assumes a 200k context
// window and never auto-compacts before llama.cpp's real limit: a
// qwen38-27b-general session (n_ctx 65024) grew past it, and the compaction
// request, which sends the whole history, was refused as well. A launch on an
// openai_compatible or ollama provider therefore reads the model's real
// window from llama.cpp's /props, through llama-swap, and hands it to the SDK.
//
// The variable is CLAUDE_CODE_MAX_CONTEXT_TOKENS, not
// CLAUDE_CODE_AUTO_COMPACT_WINDOW. Read from the 0.3.322 SDK binary: the
// latter has a 100k floor (a smaller value is treated as 100000, its own
// warning says "Set it to a size from 100k to 1M"), so it cannot express
// 65024. CLAUDE_CODE_MAX_CONTEXT_TOKENS sets the context window itself for a
// model id that does not start "claude-", with no floor, and is what the
// SDK's own unknown-model notice tells you to set.
const labContextWindowEnv = "CLAUDE_CODE_MAX_CONTEXT_TOKENS"

// The SDK's own headroom, read from the same binary. It compacts when the
// context reaches window - min(maxOutputTokens, 20000) - 13000, and an
// unknown model's maxOutputTokens defaults to 32000, so the reserve is 20000.
// For n_ctx 65024 that is 32024, and the compaction request (the history
// plus up to 20000 output tokens) fits inside 65024. So n_ctx is passed
// unchanged: a margin of our own on top would count the headroom twice.
const (
	labSDKOutputReserve = 20000
	labSDKCompactBuffer = 13000
)

// labCompactThreshold is the context size at which the SDK auto-compacts a
// session whose window is n.
func labCompactThreshold(n int) int {
	return n - labSDKOutputReserve - labSDKCompactBuffer
}

// labUsableContextWindow reports whether n is worth setting. A window whose
// threshold is not positive (33000 or less) would compact on every turn, which
// is worse than the SDK's default, so it is refused rather than set.
func labUsableContextWindow(n int) bool {
	return labCompactThreshold(n) > 0
}

const (
	// labPropsTimeout bounds the /props read. llama-swap may start the model
	// to answer it, and a cold load must not stall the launch: past this the
	// launch goes ahead with the last good window, or without the variable.
	labPropsTimeout = 2 * time.Second
	// labPropsMaxBytes bounds the body read; /props carries the chat
	// template, tens of KB.
	labPropsMaxBytes = 1 << 20
	// labContextWindowTTL is how long a window read is reused for the same
	// provider, base URL and model without asking again. A failure is never
	// cached; past the TTL a failed read falls back to the last good window,
	// which is kept for good (see withContextWindow).
	labContextWindowTTL = 10 * time.Minute
)

// labPropsURL is llama.cpp's /props for model behind llama-swap: the base URL
// without its /v1, then /upstream/<model>/props. Empty when there is no base.
func labPropsURL(base, model string) string {
	b := labAnthropicBaseURL(base)
	if b == "" {
		return ""
	}
	return b + "/upstream/" + url.PathEscape(model) + "/props"
}

// contextWindowCache holds the windows read, by provider, props URL.
type contextWindowCache struct {
	mu sync.Mutex
	m  map[string]contextWindowEntry
}

type contextWindowEntry struct {
	n  int
	at time.Time
}

// get is the last good window for key, whether one is known, and whether it
// was read inside the TTL. An entry is never dropped: past the TTL it is still
// the fallback for a read that fails.
func (c *contextWindowCache) get(key string, now time.Time) (n int, known, fresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok {
		return 0, false, false
	}
	return e.n, true, now.Sub(e.at) < labContextWindowTTL
}

func (c *contextWindowCache) put(key string, n int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]contextWindowEntry{}
	}
	c.m[key] = contextWindowEntry{n: n, at: now}
}

// fetchContextWindow reads default_generation_settings.n_ctx from propsURL.
// That n_ctx is per slot, the limit one request meets (65024 for
// qwen38-27b-general with 3 slots, the number its error quoted).
func fetchContextWindow(ctx context.Context, hc *http.Client, propsURL string, credential []byte) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, labPropsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, propsURL, nil)
	if err != nil {
		return 0, err
	}
	if len(credential) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(credential))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("props answered %d", resp.StatusCode)
	}
	var props struct {
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, labPropsMaxBytes)).Decode(&props); err != nil {
		return 0, fmt.Errorf("props is not JSON: %w", err)
	}
	return props.Settings.NCtx, nil
}

// forLaunch is what a launching path does to a checked plan: the provider's
// own addresses (withEgress), then the local model's context window
// (withContextWindow).
func (l *HarnessPlanner) forLaunch(ctx context.Context, p labPlan) (labPlan, error) {
	p, err := l.withEgress(ctx, p)
	if err != nil {
		return labPlan{}, err
	}
	return l.withContextWindow(ctx, p), nil
}

// withContextWindow sets CLAUDE_CODE_MAX_CONTEXT_TOKENS for an
// openai_compatible or ollama launch. A read that fails, or a window too small
// to use, logs a warning naming the provider and model and never refuses the
// launch. It falls back to the last good window for the same key when there is
// one: a cold model that llama-swap must load to answer /props takes longer
// than labPropsTimeout, and without the fallback that session would run with
// the SDK's 200k default for its whole life. With no prior value the variable
// is left unset, as before.
func (l *HarnessPlanner) withContextWindow(ctx context.Context, p labPlan) labPlan {
	switch ProviderKind(p.provider.Kind) {
	case KindOpenAICompatible, KindOllama:
	default:
		return p
	}
	model := p.cfg.Model
	propsURL := labPropsURL(p.provider.BaseUrl, model)
	if propsURL == "" || p.env == nil {
		return p
	}
	key := uuidString(p.provider.ID) + "\x00" + propsURL
	now := l.clock()
	last, known, fresh := l.windows.get(key, now)
	if fresh {
		p.env[labContextWindowEnv] = strconv.Itoa(last)
		return p
	}
	n, err := fetchContextWindow(ctx, l.propsHTTP(p.provider), propsURL, p.secret)
	// A window the server did report but that is too small is not a failed
	// read, so the last good one is not used for it: the model's context may
	// really have shrunk, and the old value would overshoot it.
	usable := err != nil || labUsableContextWindow(n)
	if !usable {
		err = fmt.Errorf("n_ctx %d is at or below %d", n, labSDKOutputReserve+labSDKCompactBuffer)
	}
	if err != nil {
		fields := []zap.Field{zap.String("provider", p.provider.Name), zap.String("model", model), zap.Error(err)}
		if known && usable {
			l.logger().Warn("local model context window not read; using last known "+strconv.Itoa(last), fields...)
			p.env[labContextWindowEnv] = strconv.Itoa(last)
			return p
		}
		l.logger().Warn("local model context window not read; the SDK assumes 200k and may not compact in time", fields...)
		return p
	}
	l.windows.put(key, n, now)
	p.env[labContextWindowEnv] = strconv.Itoa(n)
	return p
}

// propsHTTP is the client the /props read goes through: the provider client
// for the provider's tier, so the address rules of every other provider fetch
// apply. propsClient replaces it in tests.
func (l *HarnessPlanner) propsHTTP(row sqlc.Provider) *http.Client {
	if l.propsClient != nil {
		return l.propsClient
	}
	if l.providers == nil {
		return refuseAllClient
	}
	return l.providers.clientFor(row.OrganizationID)
}

// logger is l.log, or a no-op for a planner built without NewHarnessPlanner.
func (l *HarnessPlanner) logger() *zap.Logger {
	if l.log == nil {
		return zap.NewNop()
	}
	return l.log
}

// clock is the planner's time, for the window cache.
func (l *HarnessPlanner) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}
