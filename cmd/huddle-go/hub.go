package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations/outbox"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/settings"
)

// runBackground is app.Options.Run: everything serve runs beside the HTTP
// listener, started by core once the database, Redis and migrations are
// ready and before the listener, and never under the openapi command. It
// listens for the harness hub, starts the sessions on it, and keeps the blocked-users set fresh. It returns once ctx, which
// core cancels on SIGINT or SIGTERM, has ended and everything it started has
// stopped, so core closes the database only after the
// sessions have written their final rows.
//
// The hub's listener is not up before the HTTP listener starts: core
// starts Run in its own goroutine and does not wait for it. Until startHub
// returns, a route that launches a harness answers 503 (SessionAPI
// refuses runs before Start), which is the same answer a
// server whose runs have all ended gives. A failure here (a busy
// HUDDLE_HUB_LISTEN_ADDR, a failed sweep) is returned, and core stops the
// listener and exits non-zero, as serve did when startHub failed.
func runBackground(ctx context.Context, d deps, cfg settings.Config, log *zap.Logger) error {
	// Not before the listener: serve runs this beside it, so the health
	// check answers while the backfill works. It stops with ctx, before the
	// pool closes.
	defer d.backfill.start(ctx)()
	if d.policy != nil {
		// Every API pod reloads the policy when another changes it
		// (IMM-2194). It stops with ctx, before the pool closes.
		var wg sync.WaitGroup
		watchCtx, stopWatch := context.WithCancel(ctx)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = d.policy.WatchPolicy(watchCtx, func(msg string, err error) {
				if log != nil {
					log.Warn(msg, zap.Error(err))
				}
			})
		}()
		defer func() { stopWatch(); wg.Wait() }()
	}
	if d.runtime == nil {
		return errors.New("hub: no runtime driver")
	}
	if d.blocked != nil {
		var wg sync.WaitGroup
		blockedCtx, stopBlocked := context.WithCancel(ctx)
		wg.Add(1)
		go func() { defer wg.Done(); d.blocked.Run(blockedCtx, server.BlockedRefresh) }()
		defer func() { stopBlocked(); wg.Wait() }()
	}
	if d.integrationEvents != nil {
		// Old delivery ids are deleted hourly (IMM-2997).
		var wg sync.WaitGroup
		eventsCtx, stopEvents := context.WithCancel(ctx)
		wg.Add(1)
		go func() { defer wg.Done(); d.integrationEvents.Sweep(eventsCtx) }()
		defer func() { stopEvents(); wg.Wait() }()
	}
	if d.integrationOutbox != nil {
		// Delivers the integration outbox and sweeps it (IMM-2998). Every
		// pod runs it: claims use SKIP LOCKED, so two pods during a rollout
		// never take one row. It stops with ctx, before the pool closes.
		var wg sync.WaitGroup
		outboxCtx, stopOutbox := context.WithCancel(ctx)
		wg.Add(1)
		go func() { defer wg.Done(); outbox.Run(outboxCtx, d.integrationOutbox, nil, log) }()
		defer func() { stopOutbox(); wg.Wait() }()
	}
	if d.discovery != nil {
		// The informers stop with ctx.
		d.discovery.Start(ctx)
	}
	// The hub listens before the sessions start, so a bad
	// HUDDLE_HUB_LISTEN_ADDR stops startup rather than leaving an API that
	// cannot launch anything.
	hb, err := startHub(ctx, d.runtime, cfg, log, beforeHubCleanup(d))
	if err != nil {
		log.Error("hub failed to start", zap.Error(err))
		return err
	}
	defer hb.stop()
	if d.sessionAPI != nil {
		// Sessions end with the server, and Run waits
		// for their final status writes.
		convCtx, convCancel := context.WithCancel(ctx)
		defer func() {
			convCancel()
			if d.workflowEngine != nil {
				d.workflowEngine.Wait()
			}
			d.sessionAPI.Wait()
			if d.mcpClient != nil {
				d.mcpClient.Close()
			}
		}()
		if err := d.sessionAPI.Start(convCtx, server.HubLauncher(hb.hub)); err != nil {
			log.Error("sessions failed to start", zap.Error(err))
			return err
		}
		if d.workflowEngine != nil {
			// After the sessions' sweep, so a step whose session the last
			// server left running reads as interrupted, not live.
			if err := d.workflowEngine.Begin(convCtx); err != nil {
				log.Error("workflow engine failed to start", zap.Error(err))
				return err
			}
		}
	}
	if d.claudeLogin != nil {
		// Logins end with the server; Wait waits for their status writes.
		loginCtx, loginCancel := context.WithCancel(ctx)
		defer func() { loginCancel(); d.claudeLogin.Wait() }()
		d.claudeLogin.Start(loginCtx, server.HubLoginLauncher(hb.hub))
	}
	<-ctx.Done()
	return nil
}

// beforeHubCleanup is what startHub runs before the hub's Cleanup: the
// sessions' sweep, when serve has sessions (IMM-2129), so a
// previous server's runs are fenced before Cleanup kills their harnesses.
// See sessionRunner.Sweep.
func beforeHubCleanup(d deps) func(context.Context) error {
	if d.sessionAPI == nil {
		return nil
	}
	return d.sessionAPI.Sweep
}

// hubCleanupTimeout bounds startHub's removal of a previous run's harnesses.
const hubCleanupTimeout = 30 * time.Second

// hubStopTimeout is how long stop waits for open harness streams to end
// before closing them.
var hubStopTimeout = 5 * time.Second // a variable so a test can shorten it

// servedHub is the HarnessHub serve runs on its own gRPC listener.
type servedHub struct {
	hub  *hub.Hub
	addr net.Addr
	// advertised is the dial target the hub hands each harness.
	advertised string
	stop       func()
}

// startHub serves the HarnessHub gRPC on HUDDLE_HUB_LISTEN_ADDR, launching
// through rt. Harnesses are told to dial HUDDLE_HUB_ADVERTISE_ADDR, or with
// it empty (allowed only for the local driver, settings.Load refuses it for
// kubernetes) 127.0.0.1 on the port the hub really listens on. Before it
// serves it removes the harnesses a previous run left behind (hub.Cleanup);
// a failure there is logged, not fatal, because the leftovers are bounded by
// the agents namespace quota and the next start tries again. The hub stops
// when ctx ends or stop is called, whichever is first; stop waits up to
// hubStopTimeout for open streams and then closes them.
//
// beforeCleanup, when set, runs first and its error stops startup: serve
// passes the sessions' sweep, which must fence a previous server's
// runs before Cleanup kills their harnesses (IMM-2129).
func startHub(ctx context.Context, rt runtime.RuntimeDriver, cfg settings.Config, log *zap.Logger, beforeCleanup func(context.Context) error) (*servedHub, error) {
	if rt == nil {
		return nil, errors.New("hub: no runtime driver")
	}
	if beforeCleanup != nil {
		if err := beforeCleanup(ctx); err != nil {
			return nil, err
		}
	}
	lis, err := net.Listen("tcp", cfg.HubListenAddr)
	if err != nil {
		return nil, fmt.Errorf("HUDDLE_HUB_LISTEN_ADDR %s: %w", cfg.HubListenAddr, err)
	}
	adv := cfg.HubAdvertiseAddr
	if adv == "" {
		adv = net.JoinHostPort("127.0.0.1", strconv.Itoa(lis.Addr().(*net.TCPAddr).Port))
	}
	h := hub.New(hub.Options{Driver: rt, Addr: adv, Logger: log})
	cctx, cancel := context.WithTimeout(ctx, hubCleanupTimeout)
	if err := h.Cleanup(cctx); err != nil {
		log.Error("hub: removing a previous run's harnesses failed", zap.Error(err))
	}
	cancel()
	srv := grpc.NewServer()
	h.Register(srv)
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := srv.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			log.Error("hub gRPC serve", zap.Error(err))
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			done := make(chan struct{})
			go func() { srv.GracefulStop(); close(done) }()
			select {
			case <-done:
			case <-time.After(hubStopTimeout):
				srv.Stop()
				<-done
			}
			<-served
		})
	}
	go func() {
		select {
		case <-ctx.Done():
			stop()
		case <-served:
		}
	}()
	log.Info("harness hub serving", zap.String("addr", lis.Addr().String()), zap.String("advertised", adv))
	return &servedHub{hub: h, addr: lis.Addr(), advertised: adv, stop: stop}, nil
}
