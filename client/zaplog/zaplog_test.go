package zaplog

import (
	"bufio"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/slogtest"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/client"
)

// TestLevels: each slog level reaches zap at its own level, levels between
// round down, and the core's minimum level is honoured by Enabled.
func TestLevels(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	l := slog.New(NewHandler(zap.New(core)))
	for _, lv := range []slog.Level{slog.LevelDebug - 4, slog.LevelDebug, slog.LevelInfo, slog.LevelInfo + 2, slog.LevelWarn, slog.LevelError, slog.LevelError + 4} {
		l.Log(context.Background(), lv, lv.String())
	}
	want := []zapcore.Level{zapcore.DebugLevel, zapcore.DebugLevel, zapcore.InfoLevel, zapcore.InfoLevel,
		zapcore.WarnLevel, zapcore.ErrorLevel, zapcore.ErrorLevel}
	var got []zapcore.Level
	for _, e := range logs.All() {
		got = append(got, e.Level)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("levels %v, want %v", got, want)
	}

	warnCore, warnLogs := observer.New(zapcore.WarnLevel)
	h := NewHandler(zap.New(warnCore))
	if h.Enabled(context.Background(), slog.LevelInfo) || !h.Enabled(context.Background(), slog.LevelWarn) {
		t.Error("Enabled does not follow the zap core's level")
	}
	wl := slog.New(h)
	wl.Info("dropped")
	wl.Warn("kept")
	if n := warnLogs.Len(); n != 1 {
		t.Errorf("%d entries at a Warn core, want 1", n)
	}
}

// TestFields: attributes become zap fields of their own types, a group a
// nested object, WithAttrs and WithGroup carry over, the record's time is
// kept, and the caller is the logging call's, not this package's.
func TestFields(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	l := slog.New(NewHandler(zap.New(core, zap.AddCaller()))).With("session_id", "s1")
	l.Info("huddle event", "seq", int64(7), "ok", true, "kind", "message",
		"took", 2*time.Second, slog.Group("g", "a", 1), slog.Attr{})
	l.WithGroup("req").Error("failed", "status", 404)
	all := logs.All()
	if len(all) != 2 {
		t.Fatalf("%d entries, want 2", len(all))
	}
	m := all[0].ContextMap()
	want := map[string]any{"session_id": "s1", "seq": int64(7), "ok": true, "kind": "message",
		"took": 2 * time.Second, "g": map[string]any{"a": int64(1)}}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("fields\n got %v\nwant %v", m, want)
	}
	if all[0].Message != "huddle event" || all[0].Level != zapcore.InfoLevel || all[0].Time.IsZero() {
		t.Errorf("entry = %+v", all[0].Entry)
	}
	if !all[0].Caller.Defined || !strings.HasSuffix(all[0].Caller.File, "zaplog_test.go") {
		t.Errorf("caller = %v, want this test file", all[0].Caller)
	}
	if m := all[1].ContextMap(); !reflect.DeepEqual(m, map[string]any{"session_id": "s1", "req": map[string]any{"status": int64(404)}}) {
		t.Errorf("grouped fields = %v", m)
	}
	// A group holding only an empty attribute reaches the handler (slog
	// drops only a group with no attributes at all) and writes nothing.
	l.Info("empty", slog.Group("G", slog.Attr{}))
	if m := logs.All()[2].ContextMap(); !reflect.DeepEqual(m, map[string]any{"session_id": "s1"}) {
		t.Errorf("a group of an empty attribute wrote %v", m)
	}
	// Two handlers from one with groups pending get their own groups,
	// even when the pending list has room to grow in place.
	g := NewHandler(zap.New(core)).WithGroup("a").WithGroup("b").WithGroup("c")
	y, z := g.WithGroup("y"), g.WithGroup("z")
	slog.New(z).Info("z", "k", 1)
	slog.New(y).Info("y", "k", 1)
	wantY := map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"y": map[string]any{"k": int64(1)}}}}}
	if m := logs.All()[4].ContextMap(); !reflect.DeepEqual(m, wantY) {
		t.Errorf("sibling handler wrote %v, want %v", m, wantY)
	}
	at := time.Date(2026, 11, 15, 9, 30, 0, 0, time.UTC)
	if err := NewHandler(zap.New(core)).Handle(context.Background(), slog.NewRecord(at, slog.LevelInfo, "then", 0)); err != nil {
		t.Fatal(err)
	}
	if got := logs.All()[5].Time; !got.Equal(at) {
		t.Errorf("entry time %v, want the record's %v", got, at)
	}
}

// TestWithLogger: through a client, a failed request is logged to the zap
// logger at Error; WithLogger(nil) logs nothing.
func TestWithLogger(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":404,"detail":"no such session"}`))
	}))
	t.Cleanup(srv.Close)
	core, logs := observer.New(zapcore.DebugLevel)
	for _, opt := range []client.Option{WithLogger(zap.New(core)), WithLogger(nil)} {
		c := client.New(srv.URL, nil, opt)
		if _, err := c.GetSession(context.Background(), "p", "s"); err == nil {
			t.Fatal("GetSession succeeded")
		}
	}
	all := logs.All()
	if len(all) != 1 {
		t.Fatalf("%d entries, want 1 (none for WithLogger(nil))", len(all))
	}
	if all[0].Level != zapcore.ErrorLevel || all[0].Message != "huddle request failed" || all[0].ContextMap()["status"] != int64(404) {
		t.Errorf("entry = %+v %v", all[0].Entry, all[0].ContextMap())
	}
}

// TestWithDefaultLogger: both configs build, and dev is the development
// config (Debug enabled) while prod is not.
func TestWithDefaultLogger(t *testing.T) {
	for _, dev := range []bool{true, false} {
		opt, err := WithDefaultLogger(dev)
		if err != nil || opt == nil {
			t.Fatalf("dev %v: %v", dev, err)
		}
	}
	if c := config(true); !c.Development || c.Encoding != "console" || !c.Level.Enabled(zapcore.DebugLevel) {
		t.Errorf("dev config = development %v, encoding %q, debug %v; want zap's development config",
			c.Development, c.Encoding, c.Level.Enabled(zapcore.DebugLevel))
	}
	if c := config(false); c.Development || c.Encoding != "json" || c.Level.Enabled(zapcore.DebugLevel) {
		t.Errorf("prod config = development %v, encoding %q, debug %v; want zap's production config",
			c.Development, c.Encoding, c.Level.Enabled(zapcore.DebugLevel))
	}
}

// TestSlogtest: NewHandler passes the standard library's handler tests, the
// zero time, empty group and nested empty group cases included.
func TestSlogtest(t *testing.T) {
	var logs *observer.ObservedLogs
	slogtest.Run(t, func(*testing.T) slog.Handler {
		var core zapcore.Core
		core, logs = observer.New(zapcore.DebugLevel)
		return NewHandler(zap.New(core))
	}, func(t *testing.T) map[string]any {
		all := logs.All()
		if len(all) != 1 {
			t.Fatalf("%d entries, want 1", len(all))
		}
		m := all[0].ContextMap()
		m[slog.LevelKey] = all[0].Level.String()
		m[slog.MessageKey] = all[0].Message
		if !all[0].Time.IsZero() {
			m[slog.TimeKey] = all[0].Time
		}
		return m
	})
}

// TestProductionLogsEveryEvent: the production config does not sample, so
// N records with one message, as every event has, write N lines.
func TestProductionLogsEveryEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.json")
	cfg := config(false)
	cfg.OutputPaths = []string{path}
	z, err := cfg.Build()
	if err != nil {
		t.Fatal(err)
	}
	l := slog.New(NewHandler(z))
	const n = 1000
	for i := range n {
		l.Info("huddle event", "seq", i)
	}
	if err := z.Sync(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		lines++
	}
	if lines != n {
		t.Errorf("%d records wrote %d lines, want %d", n, lines, n)
	}
}
