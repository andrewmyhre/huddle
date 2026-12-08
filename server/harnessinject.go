// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// harnessInjectStore is what HarnessInjector reads and writes.
type harnessInjectStore interface {
	GetHarnessImage(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error)
	GetSessionHarnessCli(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionHarnessCli, error)
	RecordSessionHarnessCli(ctx context.Context, arg sqlc.RecordSessionHarnessCliParams) (sqlc.SessionHarnessCli, error)
}

// HarnessInjector decides which harness CLI image a session's launch injects
// (IMM-3087, epic IMM-3084). Every catalog image is built to receive the
// injected harness (IMM-3112), so a launch on any catalog image other than
// the builtin stock image injects one; the stock image keeps the harness
// baked into it.
//
// The first injected launch records the configured digest on the session
// (session_harness_cli) and every later launch of that session, a resume or a
// restart, reuses the recorded one whatever is configured by then, and even
// if the image has since been deleted, so a session keeps the harness it
// started on.
type HarnessInjector struct {
	store harnessInjectStore
	// cli is HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE, empty for none.
	cli string
}

// NewHarnessInjector is a HarnessInjector over pool, injecting cli (empty:
// only a session that already recorded one is injected again).
func NewHarnessInjector(pool *pgxpool.Pool, cli string) *HarnessInjector {
	h := &HarnessInjector{cli: cli}
	if pool != nil {
		h.store = sqlc.New(pool)
	}
	return h
}

// errNoHarnessCLI is a launch of a catalog image with no harness CLI image to
// inject: the image holds no harness, so the pod could never say Hello.
var errNoHarnessCLI = errors.New("the catalog image needs the harness injected, and this server has no HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE")

// ImageFor is the harness CLI image row's next launch injects, or "" for none.
func (h *HarnessInjector) ImageFor(ctx context.Context, row sqlc.Session) (string, error) {
	if h == nil || h.store == nil || !row.ImageID.Valid {
		return "", nil
	}
	// A session that recorded a harness CLI image keeps it whatever has
	// happened to its catalog image since: deleting the image must not leave
	// a harness-less image to start with no harness.
	rec, err := h.store.GetSessionHarnessCli(ctx, row.ID)
	switch {
	case err == nil:
		return rec.Image, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", fmt.Errorf("read the session's harness CLI image: %w", err)
	}
	img, err := h.store.GetHarnessImage(ctx, row.ImageID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// A deleted image with nothing recorded: the launch runs its stored
		// reference as before.
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read the session's image: %w", err)
	case img.Builtin:
		// The stock image carries its own harness.
		return "", nil
	}
	if h.cli == "" {
		return "", errNoHarnessCLI
	}
	rec, err = h.store.RecordSessionHarnessCli(ctx, sqlc.RecordSessionHarnessCliParams{SessionID: row.ID, Image: h.cli})
	if err != nil {
		return "", fmt.Errorf("record the session's harness CLI image: %w", err)
	}
	return rec.Image, nil
}

// Recorded is the harness CLI image session id ran its first injected launch
// with, "" when it has none.
func (h *HarnessInjector) Recorded(ctx context.Context, id pgtype.UUID) (string, error) {
	if h == nil || h.store == nil {
		return "", nil
	}
	rec, err := h.store.GetSessionHarnessCli(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return rec.Image, err
}
