package db

import (
	"context"
	"testing"
)

// Migration 000106 (IMM-3064): Zinc is the default palette. Rows on 'soft'
// move to 'zinc', rows on any other palette stay, the column default is 'zinc',
// and a second run changes nothing. Runs only where HUDDLE_TEST_DATABASE_URL is
// set (CI).
func TestDefaultPaletteMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000106")
	if n < 95 {
		t.Fatalf("%d migrations before 000106, want at least 95; the control is broken", n)
	}
	for u, p := range map[string]string{"u-soft": "soft", "u-zinc": "zinc", "u-ocean": "ocean", "u-baseline": "baseline"} {
		if _, err := pool.Exec(ctx, `INSERT INTO user_settings (user_id, palette) VALUES ($1, $2)`, u, p); err != nil {
			t.Fatalf("seed %s: %v", u, err)
		}
	}
	palette := func(u string) string {
		var p string
		if err := pool.QueryRow(ctx, `SELECT palette FROM user_settings WHERE user_id = $1`, u).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	colDefault := func() string {
		var d string
		if err := pool.QueryRow(ctx, `INSERT INTO user_settings (user_id) VALUES ('u-fresh-'||gen_random_uuid()::text) RETURNING palette`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if got := colDefault(); got != "soft" {
		t.Fatalf("default before the migration = %q, want soft (control)", got)
	}
	up := migrationSection(t, "000106_default_palette_zinc.sql", true)
	for run := 1; run <= 2; run++ {
		if _, err := pool.Exec(ctx, up); err != nil {
			t.Fatalf("up run %d: %v", run, err)
		}
		for u, want := range map[string]string{"u-soft": "zinc", "u-zinc": "zinc", "u-ocean": "ocean", "u-baseline": "baseline"} {
			if got := palette(u); got != want {
				t.Errorf("run %d: %s palette = %q, want %q", run, u, got, want)
			}
		}
		if got := colDefault(); got != "zinc" {
			t.Errorf("run %d: column default = %q, want zinc", run, got)
		}
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000106_default_palette_zinc.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if got := colDefault(); got != "soft" {
		t.Errorf("default after down = %q, want soft", got)
	}
	if got := palette("u-soft"); got != "zinc" {
		t.Errorf("down moved a row back: %q (it cannot know who was moved)", got)
	}
}
