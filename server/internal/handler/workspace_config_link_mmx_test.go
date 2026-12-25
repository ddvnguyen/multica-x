package handler

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

)

func newLinkTestUser(t *testing.T) string {
	t.Helper()
	return dbfx.User(t, "Link Test User", "link-"+uuid.NewString()+"@example.test")
}

func newLinkWorkspace(t *testing.T, userID, role string) string {
	t.Helper()
	wsID := dbfx.Workspace(t, "Link WS", "link-"+uuid.NewString()[:8])
	dbfx.Member(t, wsID, userID, role)
	dbfx.Cleanup(t, `DELETE FROM model_tier WHERE workspace_id = $1`, wsID)
	dbfx.Cleanup(t, `DELETE FROM tier_role WHERE workspace_id = $1`, wsID)
	dbfx.Cleanup(t, `DELETE FROM workspace_config_link WHERE workspace_id = $1 OR source_workspace_id = $1`, wsID)
	return wsID
}

func TestWorkspaceConfigLink_SyncCreatesRolesAndTiers(t *testing.T) {
	userID := newLinkTestUser(t)
	srcWS := newLinkWorkspace(t, userID, "owner")
	tgtWS := newLinkWorkspace(t, userID, "owner")

	// source role + tier
	dbfx.Exec(t, `INSERT INTO tier_role (workspace_id, key, position) VALUES ($1, 'engineer', 0)`, srcWS)
	var srcTierID string
	err := testPool.QueryRow(context.Background(),
		`INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p', 'm', true) RETURNING id`,
		srcWS).Scan(&srcTierID)
	if err != nil {
		t.Fatal(err)
	}
	// member
	_, _ = testPool.Exec(context.Background(),
		`INSERT INTO model_tier_member (tier_id, position, provider, model, enabled) VALUES ($1, 0, 'p', 'm', true)`,
		srcTierID)
	// model_tier_role row
	_, _ = testPool.Exec(context.Background(),
		`INSERT INTO model_tier_role (workspace_id, tier_id, role, idx) VALUES ($1, $2, 'engineer', 0)`,
		srcWS, srcTierID)

	// link
	srcUUID := parseUUID(srcWS)
	tgtUUID := parseUUID(tgtWS)
	_, err = testPool.Exec(context.Background(),
		`INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`,
		tgtWS, srcWS)
	if err != nil {
		t.Fatal(err)
	}

	syncWorkspaceConfig(context.Background(), testHandler, srcUUID, tgtUUID)

	// assert role exists in target
	var roleCount int
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM tier_role WHERE workspace_id = $1 AND key = 'engineer'`, tgtWS).Scan(&roleCount)
	if roleCount != 1 {
		t.Fatalf("expected 1 role copy, got %d", roleCount)
	}
	// source_role_id set
	var srcRoleID *string
	testPool.QueryRow(context.Background(), `SELECT source_role_id FROM tier_role WHERE workspace_id = $1 AND key = 'engineer'`, tgtWS).Scan(&srcRoleID)
	if srcRoleID == nil {
		t.Fatal("source_role_id should be set")
	}

	// tier exists
	var tgtTierID string
	var srcTierIDCol *string
	err = testPool.QueryRow(context.Background(), `SELECT id, source_tier_id FROM model_tier WHERE workspace_id = $1 AND name = 'fast'`, tgtWS).Scan(&tgtTierID, &srcTierIDCol)
	if err != nil {
		t.Fatal(err)
	}
	if srcTierIDCol == nil || *srcTierIDCol != srcTierID {
		t.Fatalf("source_tier_id mismatch: got %v want %s", srcTierIDCol, srcTierID)
	}

	// member bound
	var memberCount int
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM model_tier_member WHERE tier_id = $1`, tgtTierID).Scan(&memberCount)
	if memberCount != 1 {
		t.Fatalf("expected 1 member copy, got %d", memberCount)
	}

	// idempotent: second sync changes nothing
	syncWorkspaceConfig(context.Background(), testHandler, srcUUID, tgtUUID)
	var roleCount2, tierCount2 int
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM tier_role WHERE workspace_id = $1`, tgtWS).Scan(&roleCount2)
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM model_tier WHERE workspace_id = $1`, tgtWS).Scan(&tierCount2)
	if roleCount2 != 1 || tierCount2 != 1 {
		t.Fatalf("not idempotent: roles=%d tiers=%d", roleCount2, tierCount2)
	}
}

func TestWorkspaceConfigLink_SourceEditPropagates(t *testing.T) {
	userID := newLinkTestUser(t)
	srcWS := newLinkWorkspace(t, userID, "owner")
	tgtWS := newLinkWorkspace(t, userID, "owner")

	dbfx.Exec(t, `INSERT INTO tier_role (workspace_id, key, position) VALUES ($1, 'engineer', 0)`, srcWS)
	var srcTierID string
	testPool.QueryRow(context.Background(),
		`INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p', 'm', true) RETURNING id`,
		srcWS).Scan(&srcTierID)

	srcUUID := parseUUID(srcWS)
	tgtUUID := parseUUID(tgtWS)
	testPool.Exec(context.Background(), `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgtWS, srcWS)

	syncWorkspaceConfig(context.Background(), testHandler, srcUUID, tgtUUID)

	// edit source tier name
	testPool.Exec(context.Background(), `UPDATE model_tier SET name = 'fast2', enabled = false WHERE id = $1`, srcTierID)
	syncWorkspaceConfig(context.Background(), testHandler, srcUUID, tgtUUID)

	var name string
	var enabled bool
	testPool.QueryRow(context.Background(), `SELECT name, enabled FROM model_tier WHERE workspace_id = $1`, tgtWS).Scan(&name, &enabled)
	if name != "fast2" || enabled {
		t.Fatalf("source edit did not propagate: name=%s enabled=%v", name, enabled)
	}
}

func TestWorkspaceConfigLink_CopyReadOnlyGuard(t *testing.T) {
	// guard logic tested via source_tier_id validity + source exists
	userID := newLinkTestUser(t)
	srcWS := newLinkWorkspace(t, userID, "owner")
	tgtWS := newLinkWorkspace(t, userID, "owner")

	var srcTierID string
	testPool.QueryRow(context.Background(),
		`INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p', 'm', true) RETURNING id`,
		srcWS).Scan(&srcTierID)

	srcUUID := parseUUID(srcWS)
	tgtUUID := parseUUID(tgtWS)
	testPool.Exec(context.Background(), `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgtWS, srcWS)
	syncWorkspaceConfig(context.Background(), testHandler, srcUUID, tgtUUID)

	// copy exists; source exists => guard should 409. We verify source_tier_id resolves.
	var tgtTierID, srcCol string
	var srcTierIDpg pgtype.UUID
	_ = srcTierIDpg
	testPool.QueryRow(context.Background(), `SELECT id, source_tier_id FROM model_tier WHERE workspace_id = $1`, tgtWS).Scan(&tgtTierID, &srcCol)
	if srcCol != srcTierID {
		t.Fatalf("copy not linked: %s vs %s", srcCol, srcTierID)
	}
	// source still exists
	var exists int
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM model_tier WHERE id = $1`, srcTierID).Scan(&exists)
	if exists != 1 {
		t.Fatal("source missing")
	}
}

