package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// armTierCooldown arms the legacy tier row and every member of the tier, the
// shape the failure path leaves behind (task.go arms one of the two rows; the
// resolver gate and Settings badge read both).
func armTierCooldown(t *testing.T, tierID string) {
	t.Helper()
	until := time.Now().Add(48 * time.Hour).UTC()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE model_tier SET cooldown_until = $2 WHERE id = $1::uuid`, tierID, until); err != nil {
		t.Fatalf("arm tier cooldown: %v", err)
	}
	if _, err := testPool.Exec(context.Background(),
		`UPDATE model_tier_member SET cooldown_until = $2 WHERE tier_id = $1::uuid`, tierID, until); err != nil {
		t.Fatalf("arm member cooldown: %v", err)
	}
}

// cooldownRows reports whether the tier row is armed and how many member rows
// still are.
func cooldownRows(t *testing.T, tierID string) (tierArmed bool, membersArmed int) {
	t.Helper()
	var until pgtype.Timestamptz
	if err := testPool.QueryRow(context.Background(),
		`SELECT cooldown_until FROM model_tier WHERE id = $1::uuid`, tierID).Scan(&until); err != nil {
		t.Fatalf("read tier cooldown: %v", err)
	}
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM model_tier_member WHERE tier_id = $1::uuid AND cooldown_until IS NOT NULL`,
		tierID).Scan(&membersArmed); err != nil {
		t.Fatalf("read member cooldowns: %v", err)
	}
	return until.Valid, membersArmed
}

func tierMemberIDs(t *testing.T, tierID string) []string {
	t.Helper()
	rows, err := testPool.Query(context.Background(),
		`SELECT id FROM model_tier_member WHERE tier_id = $1::uuid ORDER BY position`, tierID)
	if err != nil {
		t.Fatalf("list tier members: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan tier member: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list tier members: %v", err)
	}
	return ids
}

func putTier(t *testing.T, tierID string, body map[string]any) ModelTierResponse {
	t.Helper()
	var out ModelTierResponse
	testutil.Call(t, testHandler.UpdateModelTier, withURLParams(
		newRequest(http.MethodPut, "/x", body), "id", testWorkspaceID, "tierId", tierID)).
		Want(http.StatusOK).JSON(&out)
	return out
}

func putTierMember(t *testing.T, tierID, memberID string, body map[string]any) ModelTierMemberResponse {
	t.Helper()
	var out ModelTierMemberResponse
	testutil.Call(t, testHandler.UpdateModelTierMember, withURLParams(
		newRequest(http.MethodPut, "/x", body),
		"id", testWorkspaceID, "tierId", tierID, "memberId", memberID)).
		Want(http.StatusOK).JSON(&out)
	return out
}

// M-772: an edit that changes the provider identity (or re-enables the row) is
// a supported re-enable path and clears the cooldown the old identity earned.
// A cosmetic edit keeps it, so a rename cannot bypass a live quota block.
func TestTierCooldownClearsOnProviderEdit(t *testing.T) {
	newTierTestEnv(t)
	tier := mustCreateTier(t, map[string]any{"name": "cool", "provider": "p", "model": "m1"})
	memberIDs := tierMemberIDs(t, tier.ID)
	if len(memberIDs) != 1 {
		t.Fatalf("create backfilled %d members, want 1", len(memberIDs))
	}

	// A name-only save keeps the carry-over path's behaviour.
	armTierCooldown(t, tier.ID)
	putTier(t, tier.ID, map[string]any{"name": "cool"})
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); !tierArmed || membersArmed != 1 {
		t.Fatalf("name-only edit cleared the cooldown: tier=%v members=%d", tierArmed, membersArmed)
	}

	// Changing the member's model is a provider-identity edit: the member and
	// the legacy tier mirror are both cleared.
	updated := putTierMember(t, tier.ID, memberIDs[0], map[string]any{"model": "m2"})
	if updated.CooldownUntil != "" {
		t.Fatalf("member cooldown = %q after a model change, want cleared", updated.CooldownUntil)
	}
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); tierArmed || membersArmed != 0 {
		t.Fatalf("model edit left cooldown behind: tier=%v members=%d", tierArmed, membersArmed)
	}

	// Disabling keeps the cooldown; re-enabling is the explicit re-enable and
	// clears both rows.
	armTierCooldown(t, tier.ID)
	putTier(t, tier.ID, map[string]any{"enabled": false})
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); !tierArmed || membersArmed != 1 {
		t.Fatalf("disabling cleared the cooldown: tier=%v members=%d", tierArmed, membersArmed)
	}
	reenabled := putTier(t, tier.ID, map[string]any{"enabled": true})
	if reenabled.CooldownUntil != "" {
		t.Fatalf("tier cooldown = %q after re-enable, want cleared", reenabled.CooldownUntil)
	}
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); tierArmed || membersArmed != 0 {
		t.Fatalf("re-enable left cooldown behind: tier=%v members=%d", tierArmed, membersArmed)
	}

	// A no-op member save (the dialog sends the full row) keeps a live cooldown.
	armTierCooldown(t, tier.ID)
	putTierMember(t, tier.ID, memberIDs[0], map[string]any{
		"provider": "p", "model": "m2", "provider_slots": 1, "enabled": true,
	})
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); !tierArmed || membersArmed != 1 {
		t.Fatalf("no-op member save cleared the cooldown: tier=%v members=%d", tierArmed, membersArmed)
	}
}

// M-772: the explicit clear action is owner/admin-only, 404s an unknown tier,
// drops the tier row and every member row, and is idempotent.
func TestClearTierCooldownEndpoint(t *testing.T) {
	_, memberUserID := newTierTestEnv(t)
	tier := mustCreateTier(t, map[string]any{"name": "coolreset", "provider": "p", "model": "m"})
	testutil.Call(t, testHandler.CreateModelTierMember, withURLParams(
		newRequest(http.MethodPost, "/x", map[string]any{
			"position": 1, "provider": "codebuddy", "model": "m2", "runtime_id": "", "provider_slots": 1,
		}), "id", testWorkspaceID, "tierId", tier.ID)).Want(http.StatusCreated)
	armTierCooldown(t, tier.ID)

	clear := func(userID, tierID string) *httptest.ResponseRecorder {
		req := withURLParams(newRequestAs(userID, http.MethodPost, "/x", nil),
			"id", testWorkspaceID, "tierId", tierID)
		return testutil.Call(t, testHandler.ClearModelTierCooldown, req).ResponseRecorder
	}
	if rec := clear(memberUserID, tier.ID); rec.Code != http.StatusForbidden {
		t.Fatalf("member clear = %d, want 403: %s", rec.Code, rec.Body)
	}
	if rec := clear(testUserID, "11111111-1111-1111-1111-111111111111"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tier clear = %d, want 404: %s", rec.Code, rec.Body)
	}
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); !tierArmed || membersArmed != 2 {
		t.Fatalf("rejected clears changed state: tier=%v members=%d", tierArmed, membersArmed)
	}

	var out struct {
		Tier    ModelTierResponse         `json:"tier"`
		Members []ModelTierMemberResponse `json:"members"`
	}
	testutil.Call(t, testHandler.ClearModelTierCooldown, withURLParams(
		newRequest(http.MethodPost, "/x", nil), "id", testWorkspaceID, "tierId", tier.ID)).
		Want(http.StatusOK).JSON(&out)
	if out.Tier.CooldownUntil != "" {
		t.Fatalf("tier cooldown = %q in response, want omitted", out.Tier.CooldownUntil)
	}
	if len(out.Members) != 2 {
		t.Fatalf("response members = %d, want 2", len(out.Members))
	}
	for _, m := range out.Members {
		if m.CooldownUntil != "" {
			t.Fatalf("member %s cooldown = %q in response, want omitted", m.ID, m.CooldownUntil)
		}
	}
	if tierArmed, membersArmed := cooldownRows(t, tier.ID); tierArmed || membersArmed != 0 {
		t.Fatalf("clear left cooldown behind: tier=%v members=%d", tierArmed, membersArmed)
	}

	// Idempotent when nothing is armed.
	if rec := clear(testUserID, tier.ID); rec.Code != http.StatusOK {
		t.Fatalf("second clear = %d, want 200: %s", rec.Code, rec.Body)
	}
}
