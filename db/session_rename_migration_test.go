package db

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 000032 (IMM-2663, epic IMM-2199) renames the conversation tables,
// columns, constraints, indexes and the owner-row trigger to session names.
// It is renames only, so data, foreign keys and the trigger's behaviour must
// survive, the down migration must put every name back, and nothing in the
// schema may keep the old word.

// schemaSignature lists every table, column, constraint, index, trigger and
// function the schema holds, one line each, sorted. Two signatures are equal
// when two databases are the same schema down to the names.
func schemaSignature(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	ctx := context.Background()
	var out []string
	for _, q := range []struct{ label, sql string }{
		{"table", `SELECT c.relname || ' ' || c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'S', 'v')`},
		{"column", `SELECT c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) || ' ' || a.attnotnull::text || ' ' || coalesce(pg_get_expr(d.adbin, d.adrelid), '')
			FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
			WHERE n.nspname = current_schema() AND c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped`},
		{"constraint", `SELECT c.relname || ' ' || k.conname || ' ' || pg_get_constraintdef(k.oid)
			FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema()`},
		{"index", `SELECT tablename || ' ' || indexname || ' ' || indexdef FROM pg_indexes WHERE schemaname = current_schema()`},
		{"trigger", `SELECT c.relname || ' ' || g.tgname FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = current_schema() AND NOT g.tgisinternal`},
		{"function", `SELECT p.proname || ' ' || p.prosrc FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = current_schema()`},
	} {
		rows, err := pool.Query(ctx, q.sql)
		if err != nil {
			t.Fatalf("signature %s: %v", q.label, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, q.label+": "+s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// migrationSection returns the Up or Down half of migration file name.
func migrationSection(t *testing.T, name string, up bool) string {
	t.Helper()
	b, err := fs.ReadFile(AppMigration().FS, name)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, "-- +goose Down")
	if i < 0 {
		t.Fatalf("%s has no Down section", name)
	}
	if up {
		return text[:i]
	}
	return text[i:]
}

// seedSessionRows stores, under the pre-rename names, one of every kind of
// row the rename touches, with a child session so the parent link has data.
func seedSessionRows(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	defaultOrgText := uuidText(DefaultOrganization())
	for _, q := range []string{
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
			VALUES ('44444444-4444-4444-8444-444444444463', 'ren', 'Ren', 'u1', false, '` + defaultOrgText + `')`,
		`INSERT INTO conversations (id, project_id, created_by, harness_kind, provider_name, model, status)
			VALUES ('55555555-5555-4555-8555-555555555561', '44444444-4444-4444-8444-444444444463', 'u1', 'claude-agent-sdk', 'p', 'm', 'idle')`,
		`INSERT INTO conversations (id, project_id, created_by, harness_kind, provider_name, model, status, parent_conversation_id, parent_tool_call_id, depth)
			VALUES ('55555555-5555-4555-8555-555555555562', '44444444-4444-4444-8444-444444444463', 'u1', 'claude-agent-sdk', 'p', 'm', 'idle', '55555555-5555-4555-8555-555555555561', 'tc1', 1)`,
		`INSERT INTO conversation_messages (conversation_id, n, prompt_id, prompt, sent_at, created_by)
			VALUES ('55555555-5555-4555-8555-555555555561', 1, 'p1', 'hello', now(), 'u1')`,
		`INSERT INTO conversation_events (conversation_id, seq, received_at, kind, event)
			VALUES ('55555555-5555-4555-8555-555555555561', 1, now(), 'message', '{}')`,
		`INSERT INTO conversation_attachments (id, conversation_id, media_type, data)
			VALUES ('66666666-6666-4666-8666-666666666661', '55555555-5555-4555-8555-555555555561', 'image/png', '\x00')`,
		`INSERT INTO conversation_permission_modes (conversation_id, mode, set_by)
			VALUES ('55555555-5555-4555-8555-555555555561', 'auto', 'u1')`,
		`INSERT INTO conversation_reads (user_id, conversation_id, seq)
			VALUES ('u1', '55555555-5555-4555-8555-555555555561', 1)`,
		`INSERT INTO conversation_dismissals (conversation_id) VALUES ('55555555-5555-4555-8555-555555555561')`,
		`INSERT INTO conversation_message_mentions (conversation_id, n, user_id)
			VALUES ('55555555-5555-4555-8555-555555555561', 1, 'u2')`,
		`INSERT INTO conversation_participants (conversation_id, user_id, role, state)
			VALUES ('55555555-5555-4555-8555-555555555561', 'u2', 'participant', 'invited')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("seed %.60s: %v", q, err)
		}
	}
}

// sessionRowCounts counts the rows of each renamed table under the names
// the schema has now (names is the table list in the current spelling).
func sessionRowCounts(t *testing.T, pool *pgxpool.Pool, prefix string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, tbl := range []string{"", "_messages", "_events", "_attachments", "_permission_modes", "_reads", "_dismissals", "_message_mentions", "_participants"} {
		name := prefix + tbl
		if tbl == "" {
			name = prefix + "s"
		}
		var n int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM `+name).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		counts[name] = n
	}
	return counts
}

// TestSessionRenameMigration: 000032 over a database with rows keeps the
// rows and their foreign keys, leaves no object named for a conversation,
// keeps the owner-row trigger working, and its down migration returns the
// schema to exactly what 000031 left (and the up migration then repeats).
func TestSessionRenameMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)

	full := AppMigration()
	before := fstest.MapFS{}
	entries, err := fs.ReadDir(full.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "000032" {
			continue
		}
		b, err := fs.ReadFile(full.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before[e.Name()] = &fstest.MapFile{Data: b}
	}
	if len(before) != 31 {
		t.Fatalf("%d migrations before 000032, want 31; the control is broken", len(before))
	}
	if err := coredb.MigrateWithConfig(ctx, cfg.ConnConfig, coredb.Migration{Name: full.Name, Table: full.Table, FS: before}); err != nil {
		t.Fatalf("migrate to 000031: %v", err)
	}
	seedDefaultOrganization(t, pool)
	seedSessionRows(t, pool)
	sigBefore := schemaSignature(t, pool)
	// The control: the 000031 schema does carry the old word, so the
	// no-conversation check below can fail.
	oldNames := 0
	for _, l := range sigBefore {
		if strings.Contains(l, "conversation") {
			oldNames++
		}
	}
	if oldNames < 50 {
		t.Fatalf("only %d signature lines name a conversation before 000032; the signature is broken", oldNames)
	}
	countsBefore := sessionRowCounts(t, pool, "conversation")

	migrateUp(t, cfg)
	sigAfter := schemaSignature(t, pool)
	for _, l := range sigAfter {
		// The audit kind 'conversation_title' is stored data, kept on purpose.
		if strings.Contains(l, "conversation") && !strings.HasPrefix(l, "constraint: project_audit_events ") {
			t.Errorf("000032 left an object named for a conversation: %s", l)
		}
	}
	countsAfter := sessionRowCounts(t, pool, "session")
	for old, n := range countsBefore {
		if got := countsAfter[strings.Replace(strings.Replace(old, "conversations", "sessions", 1), "conversation_", "session_", 1)]; got != n {
			t.Errorf("%s held %d rows before, its session table holds %d", old, n, got)
		}
	}
	if countsAfter["sessions"] != 2 {
		t.Fatalf("sessions holds %d rows, want 2", countsAfter["sessions"])
	}

	// The parent link and the foreign keys survived: deleting the parent
	// takes its child and every dependent row.
	var parent string
	if err := pool.QueryRow(ctx, `SELECT parent_session_id::text FROM sessions WHERE id = '55555555-5555-4555-8555-555555555562'`).Scan(&parent); err != nil || parent != "55555555-5555-4555-8555-555555555561" {
		t.Errorf("the child's parent = %q (%v), want the root", parent, err)
	}
	// The owner-row trigger, rebuilt under the new names, still writes an
	// owner participant row for a new session.
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status)
		VALUES ('55555555-5555-4555-8555-555555555563', '44444444-4444-4444-8444-444444444463', 'u3', 'claude-agent-sdk', 'p', 'm', 'idle')`); err != nil {
		t.Fatal(err)
	}
	var role, state string
	if err := pool.QueryRow(ctx, `SELECT role, state FROM session_participants WHERE session_id = '55555555-5555-4555-8555-555555555563' AND user_id = 'u3'`).Scan(&role, &state); err != nil || role != "owner" || state != "joined" {
		t.Errorf("the new session's owner row = %q %q (%v), want owner joined", role, state, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = '55555555-5555-4555-8555-555555555563'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = '55555555-5555-4555-8555-555555555561'`); err != nil {
		t.Fatalf("delete the parent: %v", err)
	}
	for tbl, n := range sessionRowCounts(t, pool, "session") {
		if n != 0 {
			t.Errorf("%s holds %d rows after deleting the parent, want 0 (a foreign key lost its cascade)", tbl, n)
		}
	}

	// Down: the schema is what 000031 left, signature line for line. (The
	// rows were deleted above; the schema is what is compared.)
	// 000033 (IMM-2673), 000034 (IMM-2702), 000035 (IMM-2708), 000036 (IMM-2710), 000037 (IMM-2725), 000038 (IMM-2716), 000039 (IMM-2718), 000040 (IMM-2753), 000041 (IMM-2741), 000042 (IMM-2733), 000043 (IMM-2754), 000045 (IMM-2761), 000046 (IMM-2728), 000047 (IMM-2742), 000048 (IMM-2730) 000049 (IMM-2762), 000050 (IMM-2747) 000051 (IMM-2744) and 000052 (IMM-2740), 000053 (IMM-2749) 000054 (IMM-2780) 000055 (IMM-2802) 000056 (IMM-2830), 000057 (IMM-2837) 000058 (IMM-2839), 000059 (IMM-2849), 000060 (IMM-2842) 000061 (IMM-2870), 000062 (IMM-2871) 000063 (IMM-2876) 000064 (IMM-2877) 000065 (IMM-2883), 000066 (IMM-2878), 000067 (IMM-2905), 000068 (IMM-2906), 000069 (IMM-2914), 000070 (IMM-2890), 000071 (IMM-2891), 000074 (IMM-2892), 000075 (IMM-2927), 000076 (IMM-2928), 000077 (IMM-2931), 000078 (IMM-2690), 000079 (IMM-2028), 000080 (IMM-2952), 000081 (IMM-2029), 000082 (IMM-2030), 000083 (IMM-2956), 000084 (IMM-2958), 000085 (IMM-2959) 000086 (IMM-2994) and 000087 (IMM-2998), 000088 (IMM-2997) 000089 (IMM-3001) 000090 (IMM-3002) and 000091 (IMM-3025), 000092 (IMM-3029) 000093 (IMM-2981) 000096 (IMM-2983), 000097 (IMM-2954), 000099 (IMM-3037), 000100 (IMM-3040), 000101 (IMM-3034) 000102 (IMM-3057), 000103 (IMM-3053) and 000104 (IMM-3006) 000105 (IMM-3060) 000106 (IMM-3064), 000108 (IMM-3094), 000109 (IMM-3094), 000110 (IMM-3109), 000111 (IMM-3087), 000112 (IMM-3091), 000113 (IMM-3113), 000114 (IMM-3115), 000115 (IMM-3136), 000116 (IMM-3150), 000117 (IMM-3173) 000118 (IMM-3164) and 000119 (IMM-3176) and 000121 (IMM-3170) and 000122 (IMM-3166) and 000123 (IMM-3179) and 000124 (IMM-3177) and 000125 (IMM-3193) and 000126 (IMM-3217) and 000127 (IMM-3220) and 000128 (IMM-3222) and 000129 (IMM-3235) and 000130 (IMM-3233) and 000131 (IMM-3258) sit on top of 000032 and are
	// applied by migrateUp: take them off first, newest first, and put them
	// back after the up below.
	if _, err := pool.Exec(ctx, migrationSection(t, "000131_workflow_sections.sql", false)); err != nil {
		t.Fatalf("down 000131: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000130_workflow_output_variables.sql", false)); err != nil {
		t.Fatalf("down 000130: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000129_workflow_run_permission_mode.sql", false)); err != nil {
		t.Fatalf("down 000129: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000128_workflow_step_yield.sql", false)); err != nil {
		t.Fatalf("down 000128: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000127_workflow_body_runs.sql", false)); err != nil {
		t.Fatalf("down 000127: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000126_workflow_step_bodies.sql", false)); err != nil {
		t.Fatalf("down 000126: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000125_workflow_join_rules.sql", false)); err != nil {
		t.Fatalf("down 000125: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000124_workflow_outputs.sql", false)); err != nil {
		t.Fatalf("down 000124: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000123_workflow_approval_gates.sql", false)); err != nil {
		t.Fatalf("down 000123: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000122_workflow_child_runs.sql", false)); err != nil {
		t.Fatalf("down 000122: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000121_workflow_step_groups.sql", false)); err != nil {
		t.Fatalf("down 000121: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000120_workflow_run_branches.sql", false)); err != nil {
		t.Fatalf("down 000120: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000119_workflow_step_output_fields.sql", false)); err != nil {
		t.Fatalf("down 000119: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000118_workflow_step_kinds.sql", false)); err != nil {
		t.Fatalf("down 000118: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000117_workflow_run_steps_session_index.sql", false)); err != nil {
		t.Fatalf("down 000117: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000116_install_integrations_source.sql", false)); err != nil {
		t.Fatalf("down 000116: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000115_session_repos_released.sql", false)); err != nil {
		t.Fatalf("down 000115: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000114_session_ends.sql", false)); err != nil {
		t.Fatalf("down 000114: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000113_harness_image_parts.sql", false)); err != nil {
		t.Fatalf("down 000113: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000112_cutover_toolbox_images.sql", false)); err != nil {
		t.Fatalf("down 000112: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000111_harness_injection.sql", false)); err != nil {
		t.Fatalf("down 000111: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000110_retire_harness_image_type.sql", false)); err != nil {
		t.Fatalf("down 000110: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000109_resource_ceiling.sql", false)); err != nil {
		t.Fatalf("down 000109: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000108_resource_limits.sql", false)); err != nil {
		t.Fatalf("down 000108: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000106_default_palette_zinc.sql", false)); err != nil {
		t.Fatalf("down 000106: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000105_session_goal_proposals.sql", false)); err != nil {
		t.Fatalf("down 000105: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000104_email_integration_rows.sql", false)); err != nil {
		t.Fatalf("down 000104: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000103_harness_image_type.sql", false)); err != nil {
		t.Fatalf("down 000103: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000102_session_goals.sql", false)); err != nil {
		t.Fatalf("down 000102: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000101_workflow_runs.sql", false)); err != nil {
		t.Fatalf("down 000101: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000100_install_integrations.sql", false)); err != nil {
		t.Fatalf("down 000100: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000099_workflow_graph_editor.sql", false)); err != nil {
		t.Fatalf("down 000099: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000097_github_pull_requests.sql", false)); err != nil {
		t.Fatalf("down 000097: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000096_project_link_external_id.sql", false)); err != nil {
		t.Fatalf("down 000096: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000093_integration_install_states.sql", false)); err != nil {
		t.Fatalf("down 000093: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000092_volumes_integration_kind.sql", false)); err != nil {
		t.Fatalf("down 000092: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000091_integration_level_configs.sql", false)); err != nil {
		t.Fatalf("down 000091: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000090_user_integration_connections.sql", false)); err != nil {
		t.Fatalf("down 000090: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000089_project_builtin_tool_selections.sql", false)); err != nil {
		t.Fatalf("down 000089: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000088_integration_event_seen.sql", false)); err != nil {
		t.Fatalf("down 000088: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000087_integration_outbox.sql", false)); err != nil {
		t.Fatalf("down 000087: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000086_organization_integrations.sql", false)); err != nil {
		t.Fatalf("down 000086: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000085_user_settings_subscription_default.sql", false)); err != nil {
		t.Fatalf("down 000085: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000084_session_subscription.sql", false)); err != nil {
		t.Fatalf("down 000084: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000083_user_claude_subscriptions.sql", false)); err != nil {
		t.Fatalf("down 000083: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000082_workflow_step_links.sql", false)); err != nil {
		t.Fatalf("down 000082: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000081_workflow_steps.sql", false)); err != nil {
		t.Fatalf("down 000081: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000080_session_branch.sql", false)); err != nil {
		t.Fatalf("down 000080: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000079_workflows.sql", false)); err != nil {
		t.Fatalf("down 000079: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000078_invitation_email_status.sql", false)); err != nil {
		t.Fatalf("down 000078: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000077_directory_audit.sql", false)); err != nil {
		t.Fatalf("down 000077: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000076_default_permission_mode.sql", false)); err != nil {
		t.Fatalf("down 000076: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000075_user_settings_timestamps.sql", false)); err != nil {
		t.Fatalf("down 000075: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000074_session_profile_resolved.sql", false)); err != nil {
		t.Fatalf("down 000074: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000071_profile_audit.sql", false)); err != nil {
		t.Fatalf("down 000071: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000070_profiles.sql", false)); err != nil {
		t.Fatalf("down 000070: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000069_project_egress_floor_grant.sql", false)); err != nil {
		t.Fatalf("down 000069: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000068_permission_rule_audit.sql", false)); err != nil {
		t.Fatalf("down 000068: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000067_tier_permission_rules.sql", false)); err != nil {
		t.Fatalf("down 000067: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000066_skill_overrides.sql", false)); err != nil {
		t.Fatalf("down 000066: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000065_session_profiles.sql", false)); err != nil {
		t.Fatalf("down 000065: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000064_skill_audit.sql", false)); err != nil {
		t.Fatalf("down 000064: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000063_skills.sql", false)); err != nil {
		t.Fatalf("down 000063: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000062_personal_tokens.sql", false)); err != nil {
		t.Fatalf("down 000062: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000061_mcp_tool_selection.sql", false)); err != nil {
		t.Fatalf("down 000061: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000060_token_rotation.sql", false)); err != nil {
		t.Fatalf("down 000060: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000059_organization_project_limit.sql", false)); err != nil {
		t.Fatalf("down 000059: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000058_token_audit.sql", false)); err != nil {
		t.Fatalf("down 000058: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000057_token_scopes.sql", false)); err != nil {
		t.Fatalf("down 000057: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000056_session_events_history_indexes.sql", false)); err != nil {
		t.Fatalf("down 000056: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000055_user_settings_palette.sql", false)); err != nil {
		t.Fatalf("down 000055: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000054_session_image_audit.sql", false)); err != nil {
		t.Fatalf("down 000054: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000053_allow_personal_mcp.sql", false)); err != nil {
		t.Fatalf("down 000053: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000052_backfills.sql", false)); err != nil {
		t.Fatalf("down 000052: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000051_mcp_tier_header_secrets.sql", false)); err != nil {
		t.Fatalf("down 000051: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000050_session_personal_mcp.sql", false)); err != nil {
		t.Fatalf("down 000050: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000049_project_egress_cidr.sql", false)); err != nil {
		t.Fatalf("down 000049: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000048_organization_provider_default.sql", false)); err != nil {
		t.Fatalf("down 000048: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000047_mcp_server_tier_audit.sql", false)); err != nil {
		t.Fatalf("down 000047: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000046_install_settings.sql", false)); err != nil {
		t.Fatalf("down 000046: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000045_project_egress_cluster.sql", false)); err != nil {
		t.Fatalf("down 000045: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000043_huddle_mail.sql", false)); err != nil {
		t.Fatalf("down 000043: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000042_personal_organization.sql", false)); err != nil {
		t.Fatalf("down 000042: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000041_mcp_server_tiers.sql", false)); err != nil {
		t.Fatalf("down 000041: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000040_organization_email.sql", false)); err != nil {
		t.Fatalf("down 000040: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000039_provider_model_capabilities.sql", false)); err != nil {
		t.Fatalf("down 000039: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000038_session_model_audit.sql", false)); err != nil {
		t.Fatalf("down 000038: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000037_install_organization.sql", false)); err != nil {
		t.Fatalf("down 000037: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000036_user_settings_theme.sql", false)); err != nil {
		t.Fatalf("down 000036: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000035_mcp_oauth_callback.sql", false)); err != nil {
		t.Fatalf("down 000035: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000034_user_settings_hooks_default.sql", false)); err != nil {
		t.Fatalf("down 000034: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000033_project_mcp_servers.sql", false)); err != nil {
		t.Fatalf("down 000033: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000032_session_tables.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	sigDown := schemaSignature(t, pool)
	if diff := signatureDiff(sigBefore, sigDown); diff != "" {
		t.Errorf("the down migration left a different schema than 000031:\n%s", diff)
	}
	// And Up again, the same as the first time.
	if _, err := pool.Exec(ctx, migrationSection(t, "000032_session_tables.sql", true)); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000033_project_mcp_servers.sql", true)); err != nil {
		t.Fatalf("up 000033 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000034_user_settings_hooks_default.sql", true)); err != nil {
		t.Fatalf("up 000034 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000035_mcp_oauth_callback.sql", true)); err != nil {
		t.Fatalf("up 000035 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000036_user_settings_theme.sql", true)); err != nil {
		t.Fatalf("up 000036 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000037_install_organization.sql", true)); err != nil {
		t.Fatalf("up 000037 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000038_session_model_audit.sql", true)); err != nil {
		t.Fatalf("up 000038 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000039_provider_model_capabilities.sql", true)); err != nil {
		t.Fatalf("up 000039 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000040_organization_email.sql", true)); err != nil {
		t.Fatalf("up 000040 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000041_mcp_server_tiers.sql", true)); err != nil {
		t.Fatalf("up 000041 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000042_personal_organization.sql", true)); err != nil {
		t.Fatalf("up 000042 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000043_huddle_mail.sql", true)); err != nil {
		t.Fatalf("up 000043 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000045_project_egress_cluster.sql", true)); err != nil {
		t.Fatalf("up 000045 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000046_install_settings.sql", true)); err != nil {
		t.Fatalf("up 000046 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000047_mcp_server_tier_audit.sql", true)); err != nil {
		t.Fatalf("up 000047 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000048_organization_provider_default.sql", true)); err != nil {
		t.Fatalf("up 000048 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000049_project_egress_cidr.sql", true)); err != nil {
		t.Fatalf("up 000049 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000050_session_personal_mcp.sql", true)); err != nil {
		t.Fatalf("up 000050 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000051_mcp_tier_header_secrets.sql", true)); err != nil {
		t.Fatalf("up 000051 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000052_backfills.sql", true)); err != nil {
		t.Fatalf("up 000052 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000053_allow_personal_mcp.sql", true)); err != nil {
		t.Fatalf("up 000053 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000054_session_image_audit.sql", true)); err != nil {
		t.Fatalf("up 000054 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000055_user_settings_palette.sql", true)); err != nil {
		t.Fatalf("up 000055 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000056_session_events_history_indexes.sql", true)); err != nil {
		t.Fatalf("up 000056 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000057_token_scopes.sql", true)); err != nil {
		t.Fatalf("up 000057 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000058_token_audit.sql", true)); err != nil {
		t.Fatalf("up 000058 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000059_organization_project_limit.sql", true)); err != nil {
		t.Fatalf("up 000059 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000060_token_rotation.sql", true)); err != nil {
		t.Fatalf("up 000060 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000061_mcp_tool_selection.sql", true)); err != nil {
		t.Fatalf("up 000061 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000062_personal_tokens.sql", true)); err != nil {
		t.Fatalf("up 000062 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000063_skills.sql", true)); err != nil {
		t.Fatalf("up 000063 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000064_skill_audit.sql", true)); err != nil {
		t.Fatalf("up 000064 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000065_session_profiles.sql", true)); err != nil {
		t.Fatalf("up 000065 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000066_skill_overrides.sql", true)); err != nil {
		t.Fatalf("up 000066 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000067_tier_permission_rules.sql", true)); err != nil {
		t.Fatalf("up 000067 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000068_permission_rule_audit.sql", true)); err != nil {
		t.Fatalf("up 000068 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000069_project_egress_floor_grant.sql", true)); err != nil {
		t.Fatalf("up 000069 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000070_profiles.sql", true)); err != nil {
		t.Fatalf("up 000070 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000071_profile_audit.sql", true)); err != nil {
		t.Fatalf("up 000071 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000074_session_profile_resolved.sql", true)); err != nil {
		t.Fatalf("up 000074 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000075_user_settings_timestamps.sql", true)); err != nil {
		t.Fatalf("up 000075 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000076_default_permission_mode.sql", true)); err != nil {
		t.Fatalf("up 000076 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000077_directory_audit.sql", true)); err != nil {
		t.Fatalf("up 000077 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000078_invitation_email_status.sql", true)); err != nil {
		t.Fatalf("up 000078 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000079_workflows.sql", true)); err != nil {
		t.Fatalf("up 000079 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000080_session_branch.sql", true)); err != nil {
		t.Fatalf("up 000080 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000081_workflow_steps.sql", true)); err != nil {
		t.Fatalf("up 000081 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000082_workflow_step_links.sql", true)); err != nil {
		t.Fatalf("up 000082 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000083_user_claude_subscriptions.sql", true)); err != nil {
		t.Fatalf("up 000083 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000084_session_subscription.sql", true)); err != nil {
		t.Fatalf("up 000084 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000085_user_settings_subscription_default.sql", true)); err != nil {
		t.Fatalf("up 000085 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000086_organization_integrations.sql", true)); err != nil {
		t.Fatalf("up 000086 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000087_integration_outbox.sql", true)); err != nil {
		t.Fatalf("up 000087 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000088_integration_event_seen.sql", true)); err != nil {
		t.Fatalf("up 000088 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000089_project_builtin_tool_selections.sql", true)); err != nil {
		t.Fatalf("up 000089 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000090_user_integration_connections.sql", true)); err != nil {
		t.Fatalf("up 000090 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000091_integration_level_configs.sql", true)); err != nil {
		t.Fatalf("up 000091 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000092_volumes_integration_kind.sql", true)); err != nil {
		t.Fatalf("up 000092 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000093_integration_install_states.sql", true)); err != nil {
		t.Fatalf("up 000093 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000096_project_link_external_id.sql", true)); err != nil {
		t.Fatalf("up 000096 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000097_github_pull_requests.sql", true)); err != nil {
		t.Fatalf("up 000097 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000099_workflow_graph_editor.sql", true)); err != nil {
		t.Fatalf("up 000099 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000100_install_integrations.sql", true)); err != nil {
		t.Fatalf("up 000100 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000101_workflow_runs.sql", true)); err != nil {
		t.Fatalf("up 000101 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000102_session_goals.sql", true)); err != nil {
		t.Fatalf("up 000102 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000103_harness_image_type.sql", true)); err != nil {
		t.Fatalf("up 000103 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000104_email_integration_rows.sql", true)); err != nil {
		t.Fatalf("up 000104 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000105_session_goal_proposals.sql", true)); err != nil {
		t.Fatalf("up 000105 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000106_default_palette_zinc.sql", true)); err != nil {
		t.Fatalf("up 000106 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000108_resource_limits.sql", true)); err != nil {
		t.Fatalf("up 000108 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000109_resource_ceiling.sql", true)); err != nil {
		t.Fatalf("up 000109 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000110_retire_harness_image_type.sql", true)); err != nil {
		t.Fatalf("up 000110 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000111_harness_injection.sql", true)); err != nil {
		t.Fatalf("up 000111 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000112_cutover_toolbox_images.sql", true)); err != nil {
		t.Fatalf("up 000112 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000113_harness_image_parts.sql", true)); err != nil {
		t.Fatalf("up 000113 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000114_session_ends.sql", true)); err != nil {
		t.Fatalf("up 000114 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000115_session_repos_released.sql", true)); err != nil {
		t.Fatalf("up 000115 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000116_install_integrations_source.sql", true)); err != nil {
		t.Fatalf("up 000116 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000117_workflow_run_steps_session_index.sql", true)); err != nil {
		t.Fatalf("up 000117 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000118_workflow_step_kinds.sql", true)); err != nil {
		t.Fatalf("up 000118 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000119_workflow_step_output_fields.sql", true)); err != nil {
		t.Fatalf("up 000119 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000120_workflow_run_branches.sql", true)); err != nil {
		t.Fatalf("up 000120 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000121_workflow_step_groups.sql", true)); err != nil {
		t.Fatalf("up 000121 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000122_workflow_child_runs.sql", true)); err != nil {
		t.Fatalf("up 000122 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000123_workflow_approval_gates.sql", true)); err != nil {
		t.Fatalf("up 000123 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000124_workflow_outputs.sql", true)); err != nil {
		t.Fatalf("up 000124 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000125_workflow_join_rules.sql", true)); err != nil {
		t.Fatalf("up 000125 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000126_workflow_step_bodies.sql", true)); err != nil {
		t.Fatalf("up 000126 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000127_workflow_body_runs.sql", true)); err != nil {
		t.Fatalf("up 000127 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000128_workflow_step_yield.sql", true)); err != nil {
		t.Fatalf("up 000128 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000129_workflow_run_permission_mode.sql", true)); err != nil {
		t.Fatalf("up 000129 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000130_workflow_output_variables.sql", true)); err != nil {
		t.Fatalf("up 000130 again: %v", err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000131_workflow_sections.sql", true)); err != nil {
		t.Fatalf("up 000131 again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}

// signatureDiff reports the lines in only one of two signatures.
func signatureDiff(a, b []string) string {
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, l := range list {
			m[l] = true
		}
		return m
	}
	ma, mb := in(a), in(b)
	var out []string
	for _, l := range a {
		if !mb[l] {
			out = append(out, "- "+l)
		}
	}
	for _, l := range b {
		if !ma[l] {
			out = append(out, "+ "+l)
		}
	}
	return strings.Join(out, "\n")
}
