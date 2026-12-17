package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/migrations"
)

// M-963 (M-953 S1): upstream v0.16.1 sync upgrade path.
//
// Fork runtime families (freebuff via fork migration 865, union restated in
// 895) live in the runtime_profile_protocol_family_check constraint. Every
// migration that restates that whitelist replaces it wholesale, so an
// upstream migration that restates it without the fork families would
// silently break freebuff profiles on upgraded databases while fresh
// installs (fork migrations apply last) keep working. These tests pin the
// upgrade path: a database at the pre-sync release must still accept
// freebuff profiles after upgrading to HEAD.

// upstreamV0161FirstNumber is the first upstream migration number added by
// the v0.16.1 sync (814_lark_app_connection). The pre-sync release state is
// every migration except upstream files from this number on; fork files
// (server/migrations/fork/) all predate the sync boundary by construction.
const upstreamV0161FirstNumber = 814

func forkUpgradeMigrationNumber(path string) (int, bool) {
	base := filepath.Base(path)
	idx := strings.IndexByte(base, '_')
	if idx <= 0 {
		return 0, false
	}
	n, err := strconv.Atoi(base[:idx])
	return n, err == nil
}

func isForkMigration(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "/fork/")
}

// TestRuntimeProfileFamilyLastWriterIsForkUnion is the static guard: in
// apply order, the last migration that (re)defines the protocol-family
// constraint must be a fork migration whose whitelist contains freebuff.
// An upstream restatement landing after it would win on upgraded databases
// and drop fork families; this fails before that ships.
func TestRuntimeProfileFamilyLastWriterIsForkUnion(t *testing.T) {
	files, err := migrations.Files("up")
	if err != nil {
		t.Fatalf("migrations.Files(up): %v", err)
	}
	var last string
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(body), "runtime_profile_protocol_family_check") &&
			strings.Contains(string(body), "ADD CONSTRAINT") {
			last = f
		}
	}
	if last == "" {
		t.Fatal("no migration defines runtime_profile_protocol_family_check")
	}
	if !isForkMigration(last) {
		t.Fatalf("last runtime_profile family constraint writer is %s (upstream); fork families such as freebuff would be dropped on upgrade", last)
	}
	body, err := os.ReadFile(last)
	if err != nil {
		t.Fatalf("read %s: %v", last, err)
	}
	if !strings.Contains(string(body), "'freebuff'") {
		t.Fatalf("fork union migration %s no longer lists freebuff in protocol_family whitelist", last)
	}
}

// TestForkUpgradePathPreV0161ToHeadKeepsFreebuffProfile migrates a scratch
// database at the pre-sync release state, writes a freebuff runtime_profile,
// upgrades to HEAD (applying the v0.16.1 upstream batch 814-832), and
// asserts the row survives and new freebuff profiles still insert.
func TestForkUpgradePathPreV0161ToHeadKeepsFreebuffProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	schema := "fork_upgrade_m963_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	lockKey := int64(rand.Uint64()&0x7fffffffffffffff) | 1
	tableFQN := schema + ".schema_migrations"

	allFiles, err := migrations.Files("up")
	if err != nil {
		t.Fatalf("migrations.Files(up): %v", err)
	}
	var prevFiles []string
	for _, f := range allFiles {
		if isForkMigration(f) {
			prevFiles = append(prevFiles, f)
			continue
		}
		if n, ok := forkUpgradeMigrationNumber(f); ok && n >= upstreamV0161FirstNumber {
			continue // v0.16.1 batch: applied only in phase 2
		}
		prevFiles = append(prevFiles, f)
	}
	if len(prevFiles) >= len(allFiles) {
		t.Fatalf("pre-sync file set (%d) is not smaller than HEAD set (%d); sync boundary constant stale?", len(prevFiles), len(allFiles))
	}

	baseURL := testDatabaseURL()
	cfg, err := pgxpool.ParseConfig(baseURL)
	if err != nil {
		t.Skipf("parse DATABASE_URL: %v", err)
	}
	// Scratch first (all tables land there); public second so extensions
	// installed cluster-wide by earlier migrations (pg_trgm) resolve.
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	poolCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	pool, err := pgxpool.NewWithConfig(poolCtx, cfg)
	cancel()
	if err != nil {
		t.Skipf("connect to Postgres: %v", err)
	}
	defer pool.Close()
	pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
	defer pingCancel()
	if err := pool.Ping(pingCtx); err != nil {
		t.Skipf("database not reachable at %s: %v", baseURL, err)
	}

	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatalf("create scratch schema: %v", err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	})

	opts := func(files []string) runOptions {
		return runOptions{
			Direction:             "up",
			Files:                 files,
			Hooks:                 hooksForDirection("up"),
			Conditions:            conditionsForDirection("up"),
			SchemaMigrationsTable: tableFQN,
			AdvisoryLockKey:       lockKey,
		}
	}

	// Phase 1: migrate at the pre-sync (previous release) state.
	if err := runMigrations(ctx, pool, opts(prevFiles)); err != nil {
		t.Fatalf("phase 1 migrate at pre-sync state: %v", err)
	}

	workspaceID := uuid.NewString()
	var profileID string
	err = pool.QueryRow(ctx, `INSERT INTO runtime_profile (workspace_id, display_name, protocol_family, command_name) VALUES ($1, 'Freebuff (pre-upgrade)', 'freebuff', 'freebuff') RETURNING id::text`, workspaceID).Scan(&profileID)
	if err != nil {
		t.Fatalf("insert freebuff profile at pre-sync state: %v", err)
	}

	// Phase 2: upgrade to HEAD.
	if err := runMigrations(ctx, pool, opts(allFiles)); err != nil {
		t.Fatalf("phase 2 upgrade to HEAD: %v", err)
	}

	var survivingFamily string
	err = pool.QueryRow(ctx, "SELECT protocol_family FROM runtime_profile WHERE id = $1", profileID).Scan(&survivingFamily)
	if err != nil {
		t.Fatalf("pre-upgrade freebuff profile did not survive upgrade: %v", err)
	}
	if survivingFamily != "freebuff" {
		t.Fatalf("surviving profile family = %q, want freebuff", survivingFamily)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO runtime_profile (workspace_id, display_name, protocol_family, command_name) VALUES ($1, 'Freebuff (post-upgrade)', 'freebuff', 'freebuff')`, workspaceID); err != nil {
		t.Fatalf("insert freebuff profile after upgrade: %v", err)
	}

	// The constraint must still reject unknown families after upgrade.
	if _, err := pool.Exec(ctx, `INSERT INTO runtime_profile (workspace_id, display_name, protocol_family, command_name) VALUES ($1, 'Bogus', 'not-a-real-family', 'bogus')`, workspaceID); err == nil {
		t.Fatal("insert with bogus protocol_family succeeded after upgrade; constraint not enforced")
	}

	var applied int
	if err := pool.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s", tableFQN)).Scan(&applied); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if applied != len(allFiles) {
		t.Fatalf("applied migrations = %d, want %d (every HEAD file recorded once)", applied, len(allFiles))
	}
}
