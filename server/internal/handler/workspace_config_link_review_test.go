package handler

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestReviewProbeAsserting(t *testing.T) {
	ctx := context.Background()
	uid := newLinkTestUser(t)
	src := newLinkWorkspace(t, uid, "owner")
	tgt := newLinkWorkspace(t, uid, "owner")
	rt := func(ws string) string {
		var id string
		if err := testPool.QueryRow(ctx, `INSERT INTO agent_runtime (workspace_id, daemon_id, name, runtime_mode, provider, status, device_info, metadata, last_seen_at, visibility, owner_id)
		VALUES ($1,'probe-machine','probe','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2) RETURNING id`, ws, uid).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM agent_runtime WHERE id=$1`, id) })
		return id
	}
	srcRT, tgtRT := rt(src), rt(tgt)

	dbfx.Exec(t, `INSERT INTO tier_role (workspace_id,key,position) VALUES ($1,'engineer',0)`, src)
	var tier string
	if err := testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id,name,idx,provider,model,enabled,runtime_id) VALUES ($1,'fast',0,'codebuddy','m',true,$2) RETURNING id`, src, srcRT).Scan(&tier); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `INSERT INTO model_tier_member (tier_id,position,provider,model,enabled,runtime_id) VALUES ($1,0,'codebuddy','m',true,$2)`, tier, srcRT)

	// link
	w := httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(uid, "POST", "/x", map[string]any{"source_workspace_id": src}), "id", tgt))
	if w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	var copyID, gotRT string
	testPool.QueryRow(ctx, `SELECT t.id, coalesce(m.runtime_id::text,'NULL') FROM model_tier t JOIN model_tier_member m ON m.tier_id=t.id WHERE t.workspace_id=$1`, tgt).Scan(&copyID, &gotRT)
	if gotRT != tgtRT {
		t.Errorf("P1 runtime not bound: %s want %s", gotRT, tgtRT)
	}

	// idempotent
	var u1, u2 string
	testPool.QueryRow(ctx, `SELECT updated_at::text FROM model_tier WHERE id=$1`, copyID).Scan(&u1)
	syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt))
	testPool.QueryRow(ctx, `SELECT updated_at::text FROM model_tier WHERE id=$1`, copyID).Scan(&u2)
	if u1 != u2 {
		t.Errorf("P2 second sync rewrote row")
	}

	// guard member add
	w = httptest.NewRecorder()
	testHandler.CreateModelTierMember(w, withURLParams(newRequestAs(uid, "POST", "/x", map[string]any{"provider": "codebuddy", "model": "z", "runtime_id": tgtRT, "position": 1}), "id", tgt, "tierId", copyID))
	if w.Code != 409 {
		t.Errorf("P3 expected 409 got %d", w.Code)
	}

	// role rename propagation
	dbfx.Exec(t, `UPDATE tier_role SET key='builder' WHERE workspace_id=$1`, src)
	syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt))
	var keys string
	testPool.QueryRow(ctx, `SELECT string_agg(key, ',') FROM tier_role WHERE workspace_id=$1`, tgt).Scan(&keys)
	if keys != "builder" {
		t.Errorf("P4 roles not propagated: %s", keys)
	}

	// unlink then delete copy
	w = httptest.NewRecorder()
	testHandler.DeleteWorkspaceConfigLink(w, withURLParam(newRequestAs(uid, "DELETE", "/x", nil), "id", tgt))
	w = httptest.NewRecorder()
	testHandler.DeleteModelTier(w, withURLParams(newRequestAs(uid, "DELETE", "/x", nil), "id", tgt, "tierId", copyID))
	if w.Code != 204 {
		t.Errorf("P5 expected 204 got %d %s", w.Code, w.Body.String())
	}

	// self-link
	w = httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(uid, "POST", "/x", map[string]any{"source_workspace_id": src}), "id", src))
	if w.Code != 400 {
		t.Errorf("P6 expected 400 got %d", w.Code)
	}
}

func TestWorkspaceConfigLink_ChainsAndFanOut(t *testing.T) {
	ctx := context.Background()
	uid := newLinkTestUser(t)
	a := newLinkWorkspace(t, uid, "owner")
	b := newLinkWorkspace(t, uid, "owner")
	c := newLinkWorkspace(t, uid, "owner")
	d := newLinkWorkspace(t, uid, "owner")
	for _, ws := range []string{a, b, c, d} {
		var rtID string
		if err := testPool.QueryRow(ctx, `INSERT INTO agent_runtime (workspace_id, daemon_id, name, runtime_mode, provider, status, device_info, metadata, last_seen_at, visibility, owner_id)
		VALUES ($1,'chain-machine','chain','local','codebuddy','online','x','{}'::jsonb,now(),'private',$2) RETURNING id`, ws, uid).Scan(&rtID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM agent_runtime WHERE id=$1`, rtID) })
	}

	var tier string
	if err := testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id,name,idx,provider,model,enabled) VALUES ($1,'fast',0,'codebuddy','m',true) RETURNING id`, a).Scan(&tier); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `INSERT INTO model_tier_member (tier_id,position,provider,model,enabled,thinking_level) VALUES ($1,0,'codebuddy','m',true,'low')`, tier)

	link := func(target, source string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(uid, "POST", "/x", map[string]any{"source_workspace_id": source}), "id", target))
		if w.Code != want {
			t.Fatalf("link: got %d want %d: %s", w.Code, want, w.Body.String())
		}
	}

	link(b, a, 200)
	link(a, c, 409) // a is already a source
	link(c, b, 409) // b is itself linked
	link(d, a, 200) // a second target on the same source

	dbfx.Exec(t, `UPDATE model_tier_member SET thinking_level='high' WHERE tier_id=$1`, tier)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(a), parseUUID(b)); err != nil {
		t.Fatal(err)
	}
	var level string
	if err := testPool.QueryRow(ctx, `SELECT m.thinking_level FROM model_tier t JOIN model_tier_member m ON m.tier_id=t.id WHERE t.workspace_id=$1`, b).Scan(&level); err != nil {
		t.Fatal(err)
	}
	if level != "high" {
		t.Errorf("thinking_level not propagated: %q", level)
	}
}
