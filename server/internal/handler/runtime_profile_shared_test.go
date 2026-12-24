package handler

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestSharedCopyFieldsEqual_Identical(t *testing.T) {
	src := db.RuntimeProfile{DisplayName: "x", ProtocolFamily: "codex", RuntimeType: "local", CommandName: "codex", Enabled: true}
	copy := src
	if !sharedCopyFieldsEqual(copy, src) {
		t.Fatal("identical fields should be equal")
	}
}

func TestSharedCopyFieldsEqual_Differs(t *testing.T) {
	src := db.RuntimeProfile{DisplayName: "x", ProtocolFamily: "codex", RuntimeType: "local", CommandName: "codex", Enabled: true}
	copy := src
	copy.Enabled = false
	if sharedCopyFieldsEqual(copy, src) {
		t.Fatal("differing fields should not be equal")
	}
}

func TestIsSharedSource_TrueOriginal(t *testing.T) {
	p := db.RuntimeProfile{}
	if !isSharedSource(p) {
		t.Fatal("plain profile should be a source")
	}
}

func TestIsSharedSource_Copy(t *testing.T) {
	p := db.RuntimeProfile{IsSharedCopy: true}
	if isSharedSource(p) {
		t.Fatal("shared copy should not be a source")
	}
}

func TestIsSharedSource_DetachedCopy(t *testing.T) {
	p := db.RuntimeProfile{IsSharedCopy: true}
	if isSharedSource(p) {
		t.Fatal("detached copy should not be a source")
	}
}

// ---- shared-runtime acceptance fixtures (M-1135 S1) -----------------------

func newSharedTestUser(t *testing.T) string {
	t.Helper()
	return dbfx.User(t, "Shared Runtime User", "shared-runtime-"+uuid.NewString()+"@example.test")
}

// newSharedWorkspace creates a workspace with userID in role and cleans up
// every runtime_profile row the sync may create there (those rows are created
// by handler SQL, not through dbfx.Insert, so they need an explicit cleanup).
func newSharedWorkspace(t *testing.T, userID, role string) string {
	t.Helper()
	wsID := dbfx.Workspace(t, "Shared Runtime WS", "shared-runtime-"+uuid.NewString()[:8])
	dbfx.Member(t, wsID, userID, role)
	dbfx.Cleanup(t, `DELETE FROM runtime_profile WHERE workspace_id = $1`, wsID)
	return wsID
}

// insertSharedProfile writes a custom runtime profile row. createdAt is a SQL
// expression such as "now() - interval '2 hours'", or "" for the default now.
func insertSharedProfile(t *testing.T, wsID, createdBy, name, daemonID, argsJSON, createdAt string, over ...testutil.Cols) string {
	t.Helper()
	cols := testutil.Cols{
		"workspace_id":    wsID,
		"display_name":    name,
		"protocol_family": "codex",
		"command_name":    "codex",
		"description":     "shared profile",
		"fixed_args":      testutil.Raw(argsJSON),
		"visibility":      "private",
		"created_by":      createdBy,
		"enabled":         true,
		"runtime_type":    "local",
		"daemon_id":       daemonID,
		"is_shared_copy":  false,
	}
	if createdAt != "" {
		cols["created_at"] = testutil.Raw(createdAt)
	}
	for _, o := range over {
		for k, v := range o {
			cols[k] = v
		}
	}
	return dbfx.Insert(t, "runtime_profile", cols)
}

func sharedProfileByID(t *testing.T, id string) db.RuntimeProfile {
	t.Helper()
	p, err := testHandler.Queries.GetRuntimeProfile(context.Background(), parseUUID(id))
	if err != nil {
		t.Fatalf("get runtime_profile %s: %v", id, err)
	}
	return p
}

func sharedProfileCount(t *testing.T, wsID, name string) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM runtime_profile WHERE workspace_id = $1 AND display_name = $2`, wsID, name)
}

func ensureSharedFor(t *testing.T, userID string) {
	t.Helper()
	ensureSharedRuntimeProfiles(context.Background(), testHandler, parseUUID(userID))
}

func patchSharedProfile(t *testing.T, userID, wsID, profileID string, body map[string]any) *testutil.Response {
	t.Helper()
	req := withURLParams(newRequestAs(userID, http.MethodPatch, "/", body), "id", wsID, "profileId", profileID)
	return testutil.Call(t, testHandler.UpdateRuntimeProfile, req)
}

func deleteSharedProfile(t *testing.T, userID, wsID, profileID string) {
	t.Helper()
	req := withURLParams(newRequestAs(userID, http.MethodDelete, "/", nil), "id", wsID, "profileId", profileID)
	testutil.Call(t, testHandler.DeleteRuntimeProfile, req).Want(http.StatusNoContent)
}

// TestRuntimeProfileShared_OwnedAdminGetCopiesMemberGetsNothing is the
// acceptance test: a runtime created in one owned workspace appears in the
// workspaces the user owns or administers on the machine, copies are private,
// a member-only workspace gets nothing, and one edit updates every copy.
func TestRuntimeProfileShared_OwnedAdminGetCopiesMemberGetsNothing(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	userID := newSharedTestUser(t)
	wsOwner := newSharedWorkspace(t, userID, "owner")
	wsAdmin := newSharedWorkspace(t, userID, "admin")
	wsMember := newSharedWorkspace(t, userID, "member")

	name := "shared-runtime-" + uuid.NewString()[:8]
	daemon := "shared-machine-" + uuid.NewString()[:8]
	sourceID := insertSharedProfile(t, wsOwner, userID, name, daemon, `'["--flag","x"]'::jsonb`, "now() - interval '1 hour'")

	ensureSharedFor(t, userID)

	src := sharedProfileByID(t, sourceID)
	if src.SourceProfileID.Valid || src.IsSharedCopy {
		t.Fatalf("source mutated by sync: source_profile_id=%v is_shared_copy=%v", src.SourceProfileID, src.IsSharedCopy)
	}

	copies := []string{}
	rows, err := testPool.Query(context.Background(), `SELECT id FROM runtime_profile WHERE workspace_id = $1`, wsAdmin)
	if err != nil {
		t.Fatalf("list admin workspace profiles: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan profile id: %v", err)
		}
		copies = append(copies, id)
	}
	rows.Close()
	if len(copies) != 1 {
		t.Fatalf("admin workspace copies = %d, want 1", len(copies))
	}
	cp := sharedProfileByID(t, copies[0])
	if !cp.SourceProfileID.Valid || uuidToString(cp.SourceProfileID) != sourceID {
		t.Fatalf("copy source_profile_id = %v, want %s", cp.SourceProfileID, sourceID)
	}
	if !cp.IsSharedCopy {
		t.Fatal("copy must be marked is_shared_copy")
	}
	if cp.Visibility != "private" {
		t.Fatalf("copy visibility = %q, want private", cp.Visibility)
	}
	if uuidToString(cp.CreatedBy) != userID {
		t.Fatalf("copy created_by = %s, want %s", uuidToString(cp.CreatedBy), userID)
	}
	if cp.DisplayName != name || cp.ProtocolFamily != src.ProtocolFamily || cp.RuntimeType != src.RuntimeType ||
		cp.CommandName != src.CommandName || cp.Description != src.Description ||
		!bytes.Equal(cp.FixedArgs, src.FixedArgs) || cp.Enabled != src.Enabled || cp.DaemonID != src.DaemonID {
		t.Fatalf("copy fields differ from source:\ncopy=%+v\nsource=%+v", cp, src)
	}

	if n := dbfx.Count(t, `SELECT count(*) FROM runtime_profile WHERE workspace_id = $1`, wsMember); n != 0 {
		t.Fatalf("member-only workspace got %d profiles, want 0", n)
	}

	renamed := "shared-renamed-" + uuid.NewString()[:8]
	patchSharedProfile(t, userID, wsOwner, sourceID, map[string]any{
		"display_name": renamed,
		"description":  "edited description",
		"fixed_args":   []string{"--new"},
		"enabled":      false,
	}).Want(http.StatusOK)

	edited := sharedProfileByID(t, copies[0])
	if edited.DisplayName != renamed {
		t.Fatalf("copy display_name = %q, want %q", edited.DisplayName, renamed)
	}
	if edited.Description.String != "edited description" {
		t.Fatalf("copy description = %q, want edited description", edited.Description.String)
	}
	if bytes.Contains(edited.FixedArgs, []byte("--new")) == false {
		t.Fatalf("copy fixed_args = %s, want --new", edited.FixedArgs)
	}
	if edited.Enabled {
		t.Fatal("copy enabled = true, want false")
	}

	// A refetch after the rename runs sync again: matching by
	// source_profile_id first must not create a duplicate copy.
	ensureSharedFor(t, userID)
	if n := dbfx.Count(t, `SELECT count(*) FROM runtime_profile WHERE workspace_id = $1`, wsAdmin); n != 1 {
		t.Fatalf("admin workspace has %d profiles after resync, want 1", n)
	}
	after := sharedProfileByID(t, copies[0])
	if uuidToString(after.SourceProfileID) != sourceID || after.DisplayName != renamed {
		t.Fatalf("copy after resync: source=%s name=%q", uuidToString(after.SourceProfileID), after.DisplayName)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM runtime_profile WHERE workspace_id = $1`, wsMember); n != 0 {
		t.Fatalf("member-only workspace got %d profiles after resync, want 0", n)
	}
}

// TestRuntimeProfileShared_CopyReadOnlyUntilSourceGone covers read-only copies
// (409), source deletion detaching copies into editable profiles, and a
// workspace delete (which removes the source row without detaching) leaving
// copies editable because the source row no longer exists.
func TestRuntimeProfileShared_CopyReadOnlyUntilSourceGone(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	userID := newSharedTestUser(t)
	wsA := newSharedWorkspace(t, userID, "owner")
	wsB := newSharedWorkspace(t, userID, "owner")
	name := "shared-ro-" + uuid.NewString()[:8]
	daemon := "shared-ro-machine-" + uuid.NewString()[:8]
	sourceID := insertSharedProfile(t, wsA, userID, name, daemon, `'["--ro"]'::jsonb`, "now() - interval '1 hour'")
	ensureSharedFor(t, userID)

	var copyID string
	testPool.QueryRow(context.Background(), `SELECT id FROM runtime_profile WHERE workspace_id = $1`, wsB).Scan(&copyID)
	if copyID == "" {
		t.Fatal("expected a copy in the second workspace")
	}

	patchSharedProfile(t, userID, wsB, copyID, map[string]any{"display_name": "try-edit-" + uuid.NewString()[:8]}).
		Want(http.StatusConflict)
	if got := sharedProfileByID(t, copyID); got.DisplayName != name {
		t.Fatalf("rejected edit changed copy display_name to %q", got.DisplayName)
	}

	deleteSharedProfile(t, userID, wsA, sourceID)
	detached := sharedProfileByID(t, copyID)
	if detached.SourceProfileID.Valid {
		t.Fatalf("source delete did not detach copy: source_profile_id=%s", uuidToString(detached.SourceProfileID))
	}
	if !detached.IsSharedCopy {
		t.Fatal("detached copy lost is_shared_copy marker")
	}
	editableName := "edited-after-delete-" + uuid.NewString()[:8]
	patchSharedProfile(t, userID, wsB, copyID, map[string]any{"display_name": editableName}).Want(http.StatusOK)
	if got := sharedProfileByID(t, copyID); got.DisplayName != editableName {
		t.Fatalf("detached copy edit did not stick: got %q", got.DisplayName)
	}

	// Workspace delete removes runtime_profile rows (workspace_delete.sql) but
	// does not detach copies. A dangling source_profile_id must not keep the
	// copy read-only forever.
	wsC := newSharedWorkspace(t, userID, "owner")
	wsD := newSharedWorkspace(t, userID, "owner")
	name2 := "shared-ws-delete-" + uuid.NewString()[:8]
	source2 := insertSharedProfile(t, wsC, userID, name2, daemon, `'["--ws"]'::jsonb`, "")
	ensureSharedFor(t, userID)
	var copy2 string
	testPool.QueryRow(context.Background(), `SELECT id FROM runtime_profile WHERE workspace_id = $1`, wsD).Scan(&copy2)
	if copy2 == "" {
		t.Fatal("expected a copy in wsD")
	}
	if _, err := testPool.Exec(context.Background(), `DELETE FROM runtime_profile WHERE id = $1`, source2); err != nil {
		t.Fatalf("simulate workspace delete cascade: %v", err)
	}
	editableName2 := "edited-after-ws-delete-" + uuid.NewString()[:8]
	patchSharedProfile(t, userID, wsD, copy2, map[string]any{"display_name": editableName2}).Want(http.StatusOK)
	if got := sharedProfileByID(t, copy2); got.DisplayName != editableName2 {
		t.Fatalf("copy after workspace delete edit = %q", got.DisplayName)
	}
}

// TestRuntimeProfileShared_Adoption covers review point 1: identical originals
// (same owner, daemon, name, protocol family, runtime type, command and fixed
// args) are adopted under the oldest one; different args/machine/owner,
// detached copies and profiles that already have copies are never adopted.
func TestRuntimeProfileShared_Adoption(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	t.Run("identical originals adopt under the oldest", func(t *testing.T) {
		userID := newSharedTestUser(t)
		ws1 := newSharedWorkspace(t, userID, "owner")
		ws2 := newSharedWorkspace(t, userID, "admin")
		ws3 := newSharedWorkspace(t, userID, "owner")
		name := "shared-adopt-" + uuid.NewString()[:8]
		daemon := "shared-adopt-machine-" + uuid.NewString()[:8]
		args := `'["--same"]'::jsonb`
		a := insertSharedProfile(t, ws1, userID, name, daemon, args, "now() - interval '3 hours'")
		b := insertSharedProfile(t, ws2, userID, name, daemon, args, "now() - interval '2 hours'")
		c := insertSharedProfile(t, ws3, userID, name, daemon, args, "now() - interval '1 hour'")

		ensureSharedFor(t, userID)

		pa, pb, pc := sharedProfileByID(t, a), sharedProfileByID(t, b), sharedProfileByID(t, c)
		if pa.SourceProfileID.Valid || pa.IsSharedCopy {
			t.Fatalf("oldest original changed: %+v", pa)
		}
		if uuidToString(pb.SourceProfileID) != a || !pb.IsSharedCopy {
			t.Fatalf("second original not adopted under oldest: source=%s shared=%v", uuidToString(pb.SourceProfileID), pb.IsSharedCopy)
		}
		if uuidToString(pc.SourceProfileID) != a || !pc.IsSharedCopy {
			t.Fatalf("third original not adopted under oldest (must not adopt via just-adopted row): source=%s shared=%v", uuidToString(pc.SourceProfileID), pc.IsSharedCopy)
		}
		for _, ws := range []string{ws1, ws2, ws3} {
			if n := sharedProfileCount(t, ws, name); n != 1 {
				t.Fatalf("workspace %s has %d copies of %s, want 1", ws, n, name)
			}
		}
	})

	t.Run("different args machine or owner are not adopted", func(t *testing.T) {
		userID := newSharedTestUser(t)
		otherUser := newSharedTestUser(t)
		ws1 := newSharedWorkspace(t, userID, "owner")
		ws2 := newSharedWorkspace(t, userID, "admin")
		ws3 := newSharedWorkspace(t, userID, "admin")
		dbfx.Member(t, ws3, otherUser, "member")
		daemon := "shared-diff-machine-" + uuid.NewString()[:8]

		nameArgs := "shared-diff-args-" + uuid.NewString()[:8]
		oArgs := insertSharedProfile(t, ws1, userID, nameArgs, daemon, `'["--a"]'::jsonb`, "now() - interval '2 hours'")
		pArgs := insertSharedProfile(t, ws2, userID, nameArgs, daemon, `'["--b"]'::jsonb`, "now() - interval '1 hour'")

		nameMachine := "shared-diff-machine-" + uuid.NewString()[:8]
		oMachine := insertSharedProfile(t, ws1, userID, nameMachine, daemon, `'["--m"]'::jsonb`, "now() - interval '2 hours'")
		pMachine := insertSharedProfile(t, ws2, userID, nameMachine, daemon+"-other", `'["--m"]'::jsonb`, "now() - interval '1 hour'")

		nameOwner := "shared-diff-owner-" + uuid.NewString()[:8]
		oOwner := insertSharedProfile(t, ws1, userID, nameOwner, daemon, `'["--o"]'::jsonb`, "now() - interval '2 hours'")
		pOwner := insertSharedProfile(t, ws3, otherUser, nameOwner, daemon, `'["--o"]'::jsonb`, "now() - interval '1 hour'")

		ensureSharedFor(t, userID)

		for label, id := range map[string]string{
			"different args":    pArgs,
			"different machine": pMachine,
			"different owner":   pOwner,
		} {
			p := sharedProfileByID(t, id)
			if p.SourceProfileID.Valid || p.IsSharedCopy {
				t.Fatalf("%s original was adopted: source=%s shared=%v", label, uuidToString(p.SourceProfileID), p.IsSharedCopy)
			}
		}
		for _, id := range []string{oArgs, oMachine, oOwner} {
			p := sharedProfileByID(t, id)
			if p.SourceProfileID.Valid || p.IsSharedCopy {
				t.Fatalf("workspace1 original was mutated: %+v", p)
			}
		}
		if n := sharedProfileCount(t, ws2, nameArgs); n != 1 {
			t.Fatalf("ws2 profiles for %s = %d, want 1 (collision left untouched)", nameArgs, n)
		}
		if n := sharedProfileCount(t, ws2, nameMachine); n != 1 {
			t.Fatalf("ws2 profiles for %s = %d, want 1", nameMachine, n)
		}
	})

	t.Run("detached copy is never adopted", func(t *testing.T) {
		userID := newSharedTestUser(t)
		ws1 := newSharedWorkspace(t, userID, "owner")
		ws2 := newSharedWorkspace(t, userID, "owner")
		name := "shared-detached-" + uuid.NewString()[:8]
		daemon := "shared-detached-machine-" + uuid.NewString()[:8]
		args := `'["--d"]'::jsonb`
		original := insertSharedProfile(t, ws1, userID, name, daemon, args, "now() - interval '2 hours'")
		detached := insertSharedProfile(t, ws2, userID, name, daemon, args, "now() - interval '4 hours'",
			testutil.Cols{"is_shared_copy": true})

		ensureSharedFor(t, userID)

		pDetached := sharedProfileByID(t, detached)
		if pDetached.SourceProfileID.Valid || !pDetached.IsSharedCopy {
			t.Fatalf("detached copy was adopted: source=%s shared=%v", uuidToString(pDetached.SourceProfileID), pDetached.IsSharedCopy)
		}
		pOriginal := sharedProfileByID(t, original)
		if pOriginal.SourceProfileID.Valid || pOriginal.IsSharedCopy {
			t.Fatalf("original was mutated by detached copy: %+v", pOriginal)
		}
		if n := sharedProfileCount(t, ws2, name); n != 1 {
			t.Fatalf("ws2 has %d profiles for %s, want 1 detached copy", n, name)
		}
	})

	t.Run("profile with copies is never adopted", func(t *testing.T) {
		userID := newSharedTestUser(t)
		ws1 := newSharedWorkspace(t, userID, "owner")
		ws2 := newSharedWorkspace(t, userID, "admin")
		ws3 := newSharedWorkspace(t, userID, "owner")
		name := "shared-has-copies-" + uuid.NewString()[:8]
		daemon := "shared-has-copies-machine-" + uuid.NewString()[:8]
		args := `'["--c"]'::jsonb`
		oldest := insertSharedProfile(t, ws1, userID, name, daemon, args, "now() - interval '3 hours'")
		withCopies := insertSharedProfile(t, ws2, userID, name, daemon, args, "now() - interval '1 hour'")
		copyOfWithCopies := insertSharedProfile(t, ws3, userID, name, daemon, args, "now() - interval '30 minutes'",
			testutil.Cols{"is_shared_copy": true, "source_profile_id": withCopies})

		ensureSharedFor(t, userID)

		pOldest := sharedProfileByID(t, oldest)
		if pOldest.SourceProfileID.Valid || pOldest.IsSharedCopy {
			t.Fatalf("oldest original changed: %+v", pOldest)
		}
		pWithCopies := sharedProfileByID(t, withCopies)
		if pWithCopies.SourceProfileID.Valid || pWithCopies.IsSharedCopy {
			t.Fatalf("profile with copies was adopted: source=%s shared=%v", uuidToString(pWithCopies.SourceProfileID), pWithCopies.IsSharedCopy)
		}
		pCopy := sharedProfileByID(t, copyOfWithCopies)
		if uuidToString(pCopy.SourceProfileID) != withCopies {
			t.Fatalf("existing copy re-pointed: source=%s, want %s", uuidToString(pCopy.SourceProfileID), withCopies)
		}
	})
}

// TestRuntimeProfileShared_FlagOffKeepsBaselineBehaviour covers review point 5:
// with mmx_shared_config off, sync is a no-op, copies are not read-only, source
// edits are not pushed and deleting a source does not detach copies.
func TestRuntimeProfileShared_FlagOffKeepsBaselineBehaviour(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	userID := newSharedTestUser(t)
	ws1 := newSharedWorkspace(t, userID, "owner")
	ws2 := newSharedWorkspace(t, userID, "owner")
	name := "shared-flag-off-" + uuid.NewString()[:8]
	daemon := "shared-flag-off-machine-" + uuid.NewString()[:8]
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, false)

	sourceID := insertSharedProfile(t, ws1, userID, name, daemon, `'["--off"]'::jsonb`, "")
	ensureSharedFor(t, userID)
	if n := dbfx.Count(t, `SELECT count(*) FROM runtime_profile WHERE workspace_id = $1`, ws2); n != 0 {
		t.Fatalf("flag off created %d profiles in ws2, want 0", n)
	}

	copyName := "shared-flag-off-copy-" + uuid.NewString()[:8]
	copyID := insertSharedProfile(t, ws2, userID, copyName, daemon, `'["--off"]'::jsonb`, "",
		testutil.Cols{"is_shared_copy": true, "source_profile_id": sourceID})

	// Flag off: a copy of an existing source is editable (no 409).
	editedCopy := "shared-flag-off-edited-" + uuid.NewString()[:8]
	patchSharedProfile(t, userID, ws2, copyID, map[string]any{"display_name": editedCopy}).Want(http.StatusOK)
	if got := sharedProfileByID(t, copyID); got.DisplayName != editedCopy {
		t.Fatalf("flag off copy edit did not stick: %q", got.DisplayName)
	}

	// Flag off: editing the source does not push to copies.
	editedSource := "shared-flag-off-source-edit-" + uuid.NewString()[:8]
	patchSharedProfile(t, userID, ws1, sourceID, map[string]any{"display_name": editedSource}).Want(http.StatusOK)
	if got := sharedProfileByID(t, copyID); got.DisplayName != editedCopy {
		t.Fatalf("flag off pushed source edit to copy: got %q", got.DisplayName)
	}

	// Flag off: deleting the source does not detach its copies.
	deleteSharedProfile(t, userID, ws1, sourceID)
	cp := sharedProfileByID(t, copyID)
	if !cp.SourceProfileID.Valid || uuidToString(cp.SourceProfileID) != sourceID {
		t.Fatalf("flag off detached copy: source_profile_id=%v", cp.SourceProfileID)
	}
	if !cp.IsSharedCopy {
		t.Fatal("flag off cleared is_shared_copy")
	}
}
