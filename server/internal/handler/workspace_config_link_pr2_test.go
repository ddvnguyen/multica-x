package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestWorkspaceConfigLink_PreviewAuthz(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	outsider := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, outsider, "member")
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'secret-tier', 0, 'p', 'm', true)`, src)

	w := httptest.NewRecorder()
	testHandler.PreviewWorkspaceConfigLink(w, withURLParam(newRequestAs(outsider, "GET", "/x?source="+src, nil), "id", tgt))
	if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
		t.Fatalf("expected authz failure, got %d %s", w.Code, w.Body.String())
	}
	_ = ctx
}

func TestWorkspaceConfigLink_Adopt(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	var srcTierID string
	testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p', 'm', true) RETURNING id`, src).Scan(&srcTierID)

	// target already has a local tier with same name
	var tgtTierID string
	testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p2', 'm2', true) RETURNING id`, tgt).Scan(&tgtTierID)

	dbfx.Exec(t, `INSERT INTO agent_runtime (workspace_id,daemon_id,name,runtime_mode,provider,status,device_info,metadata,last_seen_at,visibility,owner_id) VALUES ($1,'adoptm','adoptm','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2)`, src, owner)
	dbfx.Exec(t, `INSERT INTO agent_runtime (workspace_id,daemon_id,name,runtime_mode,provider,status,device_info,metadata,last_seen_at,visibility,owner_id) VALUES ($1,'adoptm','adoptm','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2)`, tgt, owner)
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM agent_runtime WHERE daemon_id='adoptm'`) })

	w := httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "POST", "/x", map[string]any{
		"source_workspace_id": src,
		"adopt_tiers":         []string{"fast"},
	}), "id", tgt))
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}

	var srcCol *string
	testPool.QueryRow(ctx, `SELECT source_tier_id FROM model_tier WHERE id = $1`, tgtTierID).Scan(&srcCol)
	if srcCol == nil || *srcCol != srcTierID {
		t.Fatalf("adopt did not set source_tier_id: %v (want %s)", srcCol, srcTierID)
	}
}

func TestWorkspaceConfigLink_CollisionNoAbort(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p', 'm', true)`, src)
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'mine', 5, 'p', 'm', true)`, tgt)

	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)

	dbfx.Exec(t, `UPDATE model_tier SET name = 'mine' WHERE workspace_id = $1 AND name = 'fast'`, src)
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'unrelated', 1, 'p', 'm', true)`, src)

	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("sync failed on collision: %v", err)
	}
	var n int
	testPool.QueryRow(ctx, `SELECT count(*) FROM model_tier WHERE workspace_id = $1 AND name = 'unrelated'`, tgt).Scan(&n)
	if n != 1 {
		t.Fatalf("unrelated not copied: %d", n)
	}
}

func TestWorkspaceConfigLink_Repair(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'fast', 0, 'p', 'm', true)`, src)
	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)

	// remove copy to simulate drift
	testPool.Exec(ctx, `DELETE FROM model_tier WHERE workspace_id = $1`, tgt)

	RepairWorkspaceConfigLinks(ctx, testHandler)

	var n int
	testPool.QueryRow(ctx, `SELECT count(*) FROM model_tier WHERE workspace_id = $1 AND name = 'fast'`, tgt).Scan(&n)
	if n != 1 {
		t.Fatalf("repair did not restore copy: %d", n)
	}
	_ = srcUUID
	_ = tgtUUID
}

func TestWorkspaceConfigLink_PreviewOwnerNotSourceAdmin(t *testing.T) {
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")
	// second user is owner of target but only member of source
	user2 := newLinkTestUser(t)
	dbfx.Member(t, tgt, user2, "owner")
	dbfx.Member(t, src, user2, "member")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'secret-tier', 0, 'p', 'm', true)`, src)

	w := httptest.NewRecorder()
	testHandler.PreviewWorkspaceConfigLink(w, withURLParam(newRequestAs(user2, "GET", "/x?source="+src, nil), "id", tgt))
	if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
		t.Fatalf("expected refused, got %d %s", w.Code, w.Body.String())
	}
}

func TestWorkspaceConfigLink_SwappedNamesConverge(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'a', 0, 'p', 'm', true)`, src)
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'b', 1, 'p', 'm', true)`, src)

	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID)

	// swap names in source via temp
	dbfx.Exec(t, `UPDATE model_tier SET name = 'tmp_swap' WHERE workspace_id = $1 AND name = 'a'`, src)
	dbfx.Exec(t, `UPDATE model_tier SET name = 'a' WHERE workspace_id = $1 AND name = 'b'`, src)
	dbfx.Exec(t, `UPDATE model_tier SET name = 'b' WHERE workspace_id = $1 AND name = 'tmp_swap'`, src)

	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	var names string
	testPool.QueryRow(ctx, `SELECT string_agg(name, ',' ORDER BY idx) FROM model_tier WHERE workspace_id = $1`, tgt).Scan(&names)
	if names != "b,a" {
		t.Fatalf("swapped names did not converge: got %s", names)
	}
}

func TestWorkspaceConfigLink_ReLinkKeepsOldOnFailure(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src1 := newLinkWorkspace(t, owner, "owner")
	src2 := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 't1', 0, 'p', 'm', true)`, src1)
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'boom-tier', 0, 'p', 'm', true)`, src2)

	dbfx.Exec(t, `INSERT INTO agent_runtime (workspace_id,daemon_id,name,runtime_mode,provider,status,device_info,metadata,last_seen_at,visibility,owner_id) VALUES ($1,'rl2','rl2','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2)`, src1, owner)
	dbfx.Exec(t, `INSERT INTO agent_runtime (workspace_id,daemon_id,name,runtime_mode,provider,status,device_info,metadata,last_seen_at,visibility,owner_id) VALUES ($1,'rl2','rl2','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2)`, tgt, owner)
	dbfx.Exec(t, `INSERT INTO agent_runtime (workspace_id,daemon_id,name,runtime_mode,provider,status,device_info,metadata,last_seen_at,visibility,owner_id) VALUES ($1,'rl2','rl2','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2)`, src2, owner)
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM agent_runtime WHERE daemon_id='rl2'`) })

	w := httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "POST", "/x", map[string]any{"source_workspace_id": src1}), "id", tgt))
	if w.Code != http.StatusOK {
		t.Fatalf("initial link: %d %s", w.Code, w.Body.String())
	}

	var oldSrc string
	testPool.QueryRow(ctx, `SELECT source_workspace_id FROM workspace_config_link WHERE workspace_id = $1`, tgt).Scan(&oldSrc)
	var oldTierCount int
	testPool.QueryRow(ctx, `SELECT count(*) FROM model_tier WHERE workspace_id = $1 AND name = 't1'`, tgt).Scan(&oldTierCount)

	// Make the sync step fail mid-transaction (after detach/link) so the handler
	// must roll back and preserve the old link and its copies.
	if err := testutil.ExecDDL(ctx, testPool, `CREATE OR REPLACE FUNCTION boom_relink() RETURNS trigger AS $$ BEGIN IF NEW.name = 'boom-tier' THEN RAISE EXCEPTION 'boom'; END IF; RETURN NEW; END; $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create boom_relink: %v", err)
	}
	if err := testutil.ExecDDL(ctx, testPool, `DROP TRIGGER IF EXISTS boom_relink_trg ON model_tier`); err != nil {
		t.Fatalf("drop boom_relink_trg: %v", err)
	}
	if err := testutil.ExecDDL(ctx, testPool, `CREATE TRIGGER boom_relink_trg BEFORE INSERT ON model_tier FOR EACH ROW EXECUTE FUNCTION boom_relink()`); err != nil {
		t.Fatalf("create boom_relink_trg: %v", err)
	}
	t.Cleanup(func() {
		if err := testutil.ExecDDL(ctx, testPool, `DROP TRIGGER IF EXISTS boom_relink_trg ON model_tier`); err != nil {
			t.Fatalf("cleanup drop boom_relink_trg: %v", err)
		}
		if err := testutil.ExecDDL(ctx, testPool, `DROP FUNCTION IF EXISTS boom_relink()`); err != nil {
			t.Fatalf("cleanup drop boom_relink: %v", err)
		}
	})

	w = httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "POST", "/x", map[string]any{"source_workspace_id": src2}), "id", tgt))
	if w.Code == http.StatusOK {
		t.Fatalf("expected relink failure, got 200")
	}

	var newSrc string
	testPool.QueryRow(ctx, `SELECT source_workspace_id FROM workspace_config_link WHERE workspace_id = $1`, tgt).Scan(&newSrc)
	if newSrc != oldSrc {
		t.Fatalf("old link not preserved: %s vs %s", newSrc, oldSrc)
	}
	var tierCount int
	testPool.QueryRow(ctx, `SELECT count(*) FROM model_tier WHERE workspace_id = $1 AND name = 't1'`, tgt).Scan(&tierCount)
	if tierCount != oldTierCount {
		t.Fatalf("old copied tiers not preserved: got %d want %d", tierCount, oldTierCount)
	}
	var badCount int
	testPool.QueryRow(ctx, `SELECT count(*) FROM model_tier WHERE workspace_id = $1 AND name = 'boom-tier'`, tgt).Scan(&badCount)
	if badCount != 0 {
		t.Fatalf("boom tier should not have been committed: %d", badCount)
	}
}

func TestWorkspaceConfigLink_NoTempNameLocalHolder(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'a', 0, 'p', 'm', true)`, src)
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'b', 1, 'p', 'm', true)`, src)
	// local holder in target that is not a managed copy
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'x', 0, 'p', 'm', true)`, tgt)

	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID)

	// Source renames b->x (collides with local x), then a->b.
	dbfx.Exec(t, `UPDATE model_tier SET name = 'x' WHERE workspace_id = $1 AND name = 'b'`, src)
	dbfx.Exec(t, `UPDATE model_tier SET name = 'b' WHERE workspace_id = $1 AND name = 'a'`, src)

	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	var names string
	testPool.QueryRow(ctx, `SELECT string_agg(name, ',' ORDER BY idx) FROM model_tier WHERE workspace_id = $1`, tgt).Scan(&names)
	if strings.Contains(names, "__tmp__") {
		t.Fatalf("temp name survived sync: %s", names)
	}
}

func TestWorkspaceConfigLink_NoTempNameDisabledCopy(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'a', 0, 'p', 'm', true)`, src)
	dbfx.Exec(t, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1, 'b', 1, 'p', 'm', true)`, src)

	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID)

	// delete source tier 'a' so its copy becomes disabled
	dbfx.Exec(t, `DELETE FROM model_tier WHERE workspace_id = $1 AND name = 'a'`, src)
	syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID)

	// rename source b -> a, colliding with the disabled copy of deleted a
	dbfx.Exec(t, `UPDATE model_tier SET name = 'a' WHERE workspace_id = $1 AND name = 'b'`, src)
	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	var names string
	testPool.QueryRow(ctx, `SELECT string_agg(name, ',' ORDER BY idx) FROM model_tier WHERE workspace_id = $1`, tgt).Scan(&names)
	if strings.Contains(names, "__tmp__") {
		t.Fatalf("temp name survived sync: %s", names)
	}
}
