package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

var tk = strings.Repeat("t", 32)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigRequiresToken(t *testing.T) {
	if _, err := loadConfig(env(nil)); err == nil {
		t.Fatal("started without a token")
	}
}

func TestConfigDefaultsAndOverrides(t *testing.T) {
	c, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk}))
	if err != nil || c.Root != "/data" || c.Addr != ":8081" || c.MaxEntries != 5000 || c.MaxInFlight != 64 {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk, "HUDDLE_FILES_ROOT": "/r", "HUDDLE_FILES_ADDR": ":1", "HUDDLE_FILES_MAX_LIST": "7", "HUDDLE_FILES_MAX_INFLIGHT": "9", "HUDDLE_FILES_LOG_LEVEL": "debug"}))
	if err != nil || c.Root != "/r" || c.Addr != ":1" || c.MaxEntries != 7 || c.MaxInFlight != 9 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []map[string]string{{"HUDDLE_FILES_MAX_LIST": "0"}, {"HUDDLE_FILES_MAX_INFLIGHT": "0"}, {"HUDDLE_FILES_MAX_LIST": "x"}, {"HUDDLE_FILES_LOG_LEVEL": "loud"}} {
		bad["HUDDLE_FILES_TOKEN"] = tk
		if _, err := loadConfig(env(bad)); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestConfigTokenRules(t *testing.T) {
	for _, bad := range []string{"", "short", strings.Repeat("a", 31), "  " + strings.Repeat("a", 31) + "\n"} {
		if _, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": bad})); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	c, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": " " + tk + "\n"}))
	if err != nil || c.Token != tk {
		t.Fatalf("%q %v", c.Token, err)
	}
}

func TestListenerLimits(t *testing.T) {
	s := newHTTPServer(":0", http.NewServeMux())
	if s.IdleTimeout != 60*time.Second || s.MaxHeaderBytes != 16<<10 || s.ReadHeaderTimeout != 10*time.Second || s.ReadTimeout != 30*time.Second {
		t.Fatalf("%+v", s)
	}
}

func TestBuildWiresConfig(t *testing.T) {
	hs, srv, closeStore, err := build(config{Token: tk, Root: t.TempDir(), Addr: ":0", MaxEntries: 7, MaxInFlight: 9}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if srv.MaxInFlight != 9 || hs.Handler == nil {
		t.Fatalf("%+v", srv)
	}
	if _, _, _, err := build(config{Token: tk, Root: "/nonexistent-root-xyz"}, nil); err == nil {
		t.Fatal("missing root accepted")
	}
}

func TestSweepLoopRemovesStaleTempAndStops(t *testing.T) {
	root := t.TempDir()
	const id = "11111111-1111-4111-8111-111111111111"
	dir := filepath.Join(root, broker.ProjectFolder(id))
	os.Mkdir(dir, 0o755)
	stale := filepath.Join(dir, ".huddle-upload-0123456789abcdef.tmp")
	os.WriteFile(stale, nil, 0o644)
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(stale, old, old)
	st, err := broker.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sweepLoop(ctx, st, time.Hour, slog.Default()); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(stale); err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("stale temp not swept at start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not stop")
	}
}

func TestMaxUploadTimeConfigAndWiring(t *testing.T) {
	c, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk}))
	if err != nil || c.MaxUploadDuration != broker.DefaultMaxUploadDuration {
		t.Fatal(c.MaxUploadDuration, err)
	}
	c, err = loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk, "HUDDLE_FILES_MAX_UPLOAD_TIME": "90s"}))
	if err != nil || c.MaxUploadDuration != 90*time.Second {
		t.Fatal(c.MaxUploadDuration, err)
	}
	for _, bad := range []string{"fast", "0s", "500ms", "-5s"} {
		if _, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk, "HUDDLE_FILES_MAX_UPLOAD_TIME": bad})); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	c.Root, c.Addr = t.TempDir(), ":0"
	_, srv, closeStore, err := build(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if srv.MaxUploadDuration != 90*time.Second {
		t.Fatal(srv.MaxUploadDuration)
	}
}

func TestZipCapsConfigAndWiring(t *testing.T) {
	c, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk}))
	if err != nil || c.MaxZipBytes != broker.DefaultMaxZipBytes || c.MaxZipEntries != broker.DefaultMaxZipEntries || c.MaxZipDuration != broker.DefaultMaxZipDuration || c.MaxConcurrentZips != broker.DefaultMaxConcurrentZips {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk, "HUDDLE_FILES_MAX_ZIP_BYTES": "1000", "HUDDLE_FILES_MAX_ZIP_ENTRIES": "7", "HUDDLE_FILES_MAX_ZIP_TIME": "90s", "HUDDLE_FILES_MAX_CONCURRENT_ZIPS": "9"}))
	if err != nil || c.MaxConcurrentZips != 9 || c.MaxZipBytes != 1000 || c.MaxZipEntries != 7 || c.MaxZipDuration != 90*time.Second {
		t.Fatalf("set: %+v %v", c, err)
	}
	for k, bads := range map[string][]string{
		"HUDDLE_FILES_MAX_ZIP_BYTES":       {"0", "-1", "big"},
		"HUDDLE_FILES_MAX_ZIP_ENTRIES":     {"0", "-1", "many"},
		"HUDDLE_FILES_MAX_ZIP_TIME":        {"0s", "500ms", "slow"},
		"HUDDLE_FILES_MAX_CONCURRENT_ZIPS": {"0", "-1", "x"},
	} {
		for _, bad := range bads {
			if _, err := loadConfig(env(map[string]string{"HUDDLE_FILES_TOKEN": tk, k: bad})); err == nil {
				t.Errorf("%s accepted %q", k, bad)
			}
		}
	}
	c.Root, c.Addr = t.TempDir(), ":0"
	_, srv, closeStore, err := build(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	st := srv.Store()
	if st.MaxZipBytes != 1000 || st.MaxZipEntries != 7 || srv.MaxZipDuration != 90*time.Second || srv.MaxConcurrentZips != 9 {
		t.Fatalf("not wired: %d %d %v", st.MaxZipBytes, st.MaxZipEntries, srv.MaxZipDuration)
	}
}
