package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func linkInsertRuntime(t *testing.T, ws, owner, daemon, provider string) string {
	t.Helper()
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_runtime WHERE daemon_id = $1`, daemon)
	})
	var id string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO agent_runtime (
			workspace_id, daemon_id, name, runtime_mode, provider, status,
			device_info, metadata, last_seen_at, visibility, owner_id
		) VALUES ($1, $2, $2, 'local', $3, 'online', 'x', '{}'::jsonb, now(), 'private', $4)
		RETURNING id
	`, ws, daemon, provider, owner).Scan(&id); err != nil {
		t.Fatalf("insert runtime: %v", err)
	}
	return id
}

func linkInsertSkill(t *testing.T, ws, name, content string, files map[string]string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO skill (workspace_id, name, description, content, config) VALUES ($1, $2, $3, $4, '{}'::jsonb) RETURNING id`,
		ws, name, name+" description", content).Scan(&id); err != nil {
		t.Fatalf("insert skill: %v", err)
	}
	for path, body := range files {
		if _, err := testPool.Exec(context.Background(),
			`INSERT INTO skill_file (skill_id, path, content) VALUES ($1, $2, $3)`, id, path, body); err != nil {
			t.Fatalf("insert skill file: %v", err)
		}
	}
	return id
}

type linkAgentOpts struct {
	RuntimeID      string
	OwnerID        string
	Instructions   string
	Model          string
	CustomEnv      string
	McpConfig      string
	Visibility     string
	PermissionMode string
	UseTiers       bool
}

func linkInsertAgent(t *testing.T, ws, name string, o linkAgentOpts) string {
	t.Helper()
	if o.CustomEnv == "" {
		o.CustomEnv = "{}"
	}
	if o.Visibility == "" {
		o.Visibility = "workspace"
	}
	if o.PermissionMode == "" {
		o.PermissionMode = "private"
	}
	var id string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO agent (
			workspace_id, name, description, instructions, runtime_mode, runtime_id, owner_id,
			model, custom_env, mcp_config, use_tiers, visibility, permission_mode, subtype
		) VALUES (
			$1, $2, $2 || ' description', $3, 'local', NULLIF($4, '')::uuid, NULLIF($5, '')::uuid,
			$6, $7::jsonb, NULLIF($8, '')::jsonb, $9, $10, $11, 'agent'
		) RETURNING id
	`, ws, name, o.Instructions, o.RuntimeID, o.OwnerID, o.Model, o.CustomEnv, o.McpConfig,
		o.UseTiers, o.Visibility, o.PermissionMode).Scan(&id); err != nil {
		t.Fatalf("insert agent: %v", err)
	}
	return id
}

func TestWorkspaceConfigLink_SkillsAndAgentsSync(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	srcRT := linkInsertRuntime(t, src, owner, "s4sync", "codebuddy")
	tgtRT := linkInsertRuntime(t, tgt, owner, "s4sync", "codebuddy")
	srcSkill := linkInsertSkill(t, src, "planner", "# Planner", map[string]string{"notes.txt": "hello"})

	var srcTier string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled)
		VALUES ($1, 'fast', 0, 'p', 'm', true) RETURNING id
	`, src).Scan(&srcTier); err != nil {
		t.Fatal(err)
	}
	srcAgent := linkInsertAgent(t, src, "worker", linkAgentOpts{
		RuntimeID:    srcRT,
		OwnerID:      owner,
		Instructions: "do the work",
		Model:        "m1",
		CustomEnv:    `{"API_KEY":"sekret"}`,
		McpConfig:    `{"url":"http://mcp","token":"tok"}`,
		Visibility:   "workspace",
		UseTiers:     true,
	})
	dbfx.Exec(t, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2)`, srcAgent, srcTier)
	dbfx.Exec(t, `INSERT INTO agent_skill (agent_id, skill_id, enabled) VALUES ($1, $2, true)`, srcAgent, srcSkill)
	dbfx.Exec(t, `INSERT INTO mmx_agent_skill_load_mode (agent_id, skill_id, load_mode) VALUES ($1, $2, 'deferred')`, srcAgent, srcSkill)

	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("sync: %v", err)
	}

	var tgtSkill, tgtSkillContent string
	if err := testPool.QueryRow(ctx, `SELECT id, content FROM skill WHERE workspace_id = $1 AND name = 'planner'`, tgt).Scan(&tgtSkill, &tgtSkillContent); err != nil {
		t.Fatalf("copied skill missing: %v", err)
	}
	if tgtSkillContent != "# Planner" {
		t.Fatalf("skill content = %q", tgtSkillContent)
	}
	var fileContent string
	if err := testPool.QueryRow(ctx, `SELECT content FROM skill_file WHERE skill_id = $1 AND path = 'notes.txt'`, tgtSkill).Scan(&fileContent); err != nil || fileContent != "hello" {
		t.Fatalf("skill file not copied: %v %q", err, fileContent)
	}
	var skillTarget string
	if err := testPool.QueryRow(ctx, `SELECT copies->'skill'->>$2 FROM workspace_config_link WHERE workspace_id = $1`, tgt, srcSkill).Scan(&skillTarget); err != nil || skillTarget != tgtSkill {
		t.Fatalf("skill copy mapping wrong: %v %s", err, skillTarget)
	}

	var tgtAgent, copyRT string
	var instructions, model, customEnv string
	var mcpConfig *string
	if err := testPool.QueryRow(ctx, `
		SELECT id, instructions, model, custom_env::text, mcp_config::text, runtime_id::text
		FROM agent WHERE workspace_id = $1 AND name = 'worker'
	`, tgt).Scan(&tgtAgent, &instructions, &model, &customEnv, &mcpConfig, &copyRT); err != nil {
		t.Fatalf("copied agent missing: %v", err)
	}
	if instructions != "do the work" || model != "m1" {
		t.Fatalf("agent config not copied: instructions=%q model=%q", instructions, model)
	}
	if copyRT != tgtRT {
		t.Fatalf("runtime not translated: got %s want %s", copyRT, tgtRT)
	}
	// Secrets are never copied.
	if customEnv != "{}" || mcpConfig != nil {
		t.Fatalf("secrets copied: env=%s mcp=%v", customEnv, mcpConfig)
	}
	var agentTarget string
	if err := testPool.QueryRow(ctx, `SELECT copies->'agent'->>$2 FROM workspace_config_link WHERE workspace_id = $1`, tgt, srcAgent).Scan(&agentTarget); err != nil || agentTarget != tgtAgent {
		t.Fatalf("agent copy mapping wrong: %v %s", err, agentTarget)
	}

	// agent_tier + agent_skill + load mode are mapped to the copies.
	var tierLink bool
	if err := testPool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM agent_tier at
			JOIN model_tier t ON t.id = at.tier_id
			WHERE at.agent_id = $1 AND t.workspace_id = $2 AND t.source_tier_id = $3::uuid
		)
	`, tgtAgent, tgt, srcTier).Scan(&tierLink); err != nil || !tierLink {
		t.Fatalf("agent_tier not mapped: %v %v", err, tierLink)
	}
	var skillLink bool
	if err := testPool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM agent_skill ask
			WHERE ask.agent_id = $1 AND ask.skill_id = $2 AND ask.enabled
		)
	`, tgtAgent, tgtSkill).Scan(&skillLink); err != nil || !skillLink {
		t.Fatalf("agent_skill not mapped: %v %v", err, skillLink)
	}
	var loadMode string
	if err := testPool.QueryRow(ctx, `SELECT load_mode FROM mmx_agent_skill_load_mode WHERE agent_id = $1 AND skill_id = $2`, tgtAgent, tgtSkill).Scan(&loadMode); err != nil || loadMode != "deferred" {
		t.Fatalf("load mode not copied: %v %q", err, loadMode)
	}

	// Idempotent: second sync keeps ids.
	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	var tgtAgent2, tgtSkill2 string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'worker'`, tgt).Scan(&tgtAgent2); err != nil {
		t.Fatal(err)
	}
	if err := testPool.QueryRow(ctx, `SELECT id FROM skill WHERE workspace_id = $1 AND name = 'planner'`, tgt).Scan(&tgtSkill2); err != nil {
		t.Fatal(err)
	}
	if tgtAgent2 != tgtAgent || tgtSkill2 != tgtSkill {
		t.Fatalf("second sync changed copy ids: agent %s->%s skill %s->%s", tgtAgent, tgtAgent2, tgtSkill, tgtSkill2)
	}

	// A later sync must not overwrite secrets set locally on the copy.
	dbfx.Exec(t, `UPDATE agent SET custom_env = '{"LOCAL":"keep"}'::jsonb, mcp_config = '{"local":true}'::jsonb WHERE id = $1`, tgtAgent)
	dbfx.Exec(t, `UPDATE agent SET custom_env = '{"API_KEY":"rotated"}'::jsonb WHERE id = $1`, srcAgent)
	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("third sync: %v", err)
	}
	var keptEnv string
	if err := testPool.QueryRow(ctx, `SELECT custom_env::text FROM agent WHERE id = $1`, tgtAgent).Scan(&keptEnv); err != nil {
		t.Fatal(err)
	}
	if keptEnv != `{"LOCAL": "keep"}` && keptEnv != `{"LOCAL":"keep"}` {
		t.Fatalf("local secrets overwritten by sync: %s", keptEnv)
	}
}

func TestWorkspaceConfigLink_NoSecretsCopied(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	srcAgent := linkInsertAgent(t, src, "secretive", linkAgentOpts{
		OwnerID:   owner,
		CustomEnv: `{"TOKEN":"top-secret","OTHER":"also-secret"}`,
		McpConfig: `{"command":"npx","env":{"KEY":"secret"}}`,
	})
	// sealed variants also must not be copied
	dbfx.Exec(t, `UPDATE agent SET custom_env_sealed = E'\\xdeadbeef'::bytea, mcp_config_sealed = E'\\xbeef'::bytea WHERE id = $1`, srcAgent)

	srcUUID := parseUUID(src)
	tgtUUID := parseUUID(tgt)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, srcUUID, tgtUUID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var envText string
	var mcpText, envSealed, mcpSealed *string
	if err := testPool.QueryRow(ctx, `
		SELECT custom_env::text, mcp_config::text, custom_env_sealed::text, mcp_config_sealed::text
		FROM agent WHERE workspace_id = $1 AND name = 'secretive'
	`, tgt).Scan(&envText, &mcpText, &envSealed, &mcpSealed); err != nil {
		t.Fatalf("copy missing: %v", err)
	}
	if strings.Contains(envText, "secret") || mcpText != nil || envSealed != nil || mcpSealed != nil {
		t.Fatalf("secrets leaked into copy: env=%s mcp=%v envSealed=%v mcpSealed=%v", envText, mcpText, envSealed, mcpSealed)
	}
	if envText != "{}" {
		t.Fatalf("copy env should be empty object, got %s", envText)
	}
	// The copy reports needs_setup until local secrets are set.
	var copyID string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'secretive'`, tgt).Scan(&copyID); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := withURLParam(newRequestAs(owner, "GET", "/api/agents/"+copyID, nil), "id", copyID)
	req.Header.Set("X-Workspace-ID", tgt)
	testHandler.GetAgent(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("get copy: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		NeedsSetup bool `json:"needs_setup"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.NeedsSetup {
		t.Fatalf("copy should show needs_setup=true: %s", w.Body.String())
	}
	listNeedsSetup := func() bool {
		w := httptest.NewRecorder()
		req := newRequestAs(owner, "GET", "/api/agents", nil)
		req.Header.Set("X-Workspace-ID", tgt)
		testHandler.ListAgents(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("list agents: %d %s", w.Code, w.Body.String())
		}
		var list []struct {
			ID         string `json:"id"`
			NeedsSetup bool   `json:"needs_setup"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.ID == copyID {
				return a.NeedsSetup
			}
		}
		t.Fatalf("copy %s missing from ListAgents", copyID)
		return false
	}
	if !listNeedsSetup() {
		t.Fatal("ListAgents should report needs_setup=true for the copy")
	}
	dbfx.Exec(t, `UPDATE agent SET custom_env = '{"LOCAL":"set"}'::jsonb WHERE id = $1`, copyID)
	w = httptest.NewRecorder()
	req = withURLParam(newRequestAs(owner, "GET", "/api/agents/"+copyID, nil), "id", copyID)
	req.Header.Set("X-Workspace-ID", tgt)
	testHandler.GetAgent(w, req)
	got.NeedsSetup = false
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.NeedsSetup {
		t.Fatalf("needs_setup should clear after local secrets are set: %s", w.Body.String())
	}
	if listNeedsSetup() {
		t.Fatal("ListAgents needs_setup should clear after local secrets are set")
	}
}

func TestWorkspaceConfigLink_PreviewActionsAndAdopt(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	// runtime matches between source and target for "new-agent"
	srcRT := linkInsertRuntime(t, src, owner, "s4prev", "codebuddy")
	linkInsertRuntime(t, tgt, owner, "s4prev", "codebuddy")
	// runtime only in source for "orphan-agent" -> no_runtime
	srcOnlyRT := linkInsertRuntime(t, src, owner, "s4prevonly", "codebuddy")

	linkInsertSkill(t, src, "fresh-skill", "fresh", nil)
	srcAdoptSkill := linkInsertSkill(t, src, "cv-create", "from-source", nil)
	tgtAdoptSkill := linkInsertSkill(t, tgt, "cv-create", "local-content", nil)

	srcAdoptAgent := linkInsertAgent(t, src, "adopt-me", linkAgentOpts{
		RuntimeID:    srcRT,
		OwnerID:      owner,
		Instructions: "source instructions",
		CustomEnv:    `{"SOURCE_SECRET":"do-not-copy"}`,
	})
	tgtAdoptAgent := linkInsertAgent(t, tgt, "adopt-me", linkAgentOpts{
		OwnerID:   owner,
		CustomEnv: `{"LOCAL_OWN":"keep"}`,
	})
	// history referencing the local agent must survive adoption
	var issueID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, assignee_type, assignee_id, position, number)
		VALUES ($1, 'existing history', 'todo', 'none', 'member', $2, 'agent', $3, 0, 9001)
		RETURNING id
	`, tgt, owner, tgtAdoptAgent).Scan(&issueID); err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	linkInsertAgent(t, src, "new-agent", linkAgentOpts{RuntimeID: srcRT, OwnerID: owner})
	linkInsertAgent(t, src, "orphan-agent", linkAgentOpts{RuntimeID: srcOnlyRT, OwnerID: owner, CustomEnv: `{"X":"y"}`})

	w := httptest.NewRecorder()
	testHandler.PreviewWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "GET", "/x?source="+src, nil), "id", tgt))
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	var preview struct {
		Skills []struct {
			Name      string `json:"name"`
			Action    string `json:"action"`
			Adoptable bool   `json:"adoptable"`
		} `json:"skills"`
		Agents []struct {
			Name         string `json:"name"`
			Action       string `json:"action"`
			Adoptable    bool   `json:"adoptable"`
			RuntimeBound bool   `json:"runtime_bound"`
			NeedsSetup   bool   `json:"needs_setup"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v %s", err, w.Body.String())
	}
	skillActions := map[string]string{}
	for _, s := range preview.Skills {
		skillActions[s.Name] = s.Action
	}
	if skillActions["fresh-skill"] != "create" || skillActions["cv-create"] != "skip" {
		t.Fatalf("preview skill actions wrong: %+v", preview.Skills)
	}
	agentActions := map[string]string{}
	agentBound := map[string]bool{}
	agentNeeds := map[string]bool{}
	agentAdopt := map[string]bool{}
	for _, a := range preview.Agents {
		agentActions[a.Name] = a.Action
		agentBound[a.Name] = a.RuntimeBound
		agentNeeds[a.Name] = a.NeedsSetup
		agentAdopt[a.Name] = a.Adoptable
	}
	if agentActions["adopt-me"] != "skip" || !agentAdopt["adopt-me"] {
		t.Fatalf("adopt-me preview wrong: %+v", preview.Agents)
	}
	if agentActions["new-agent"] != "create" || !agentBound["new-agent"] {
		t.Fatalf("new-agent preview wrong: %+v", preview.Agents)
	}
	if agentActions["orphan-agent"] != "no_runtime" || agentBound["orphan-agent"] {
		t.Fatalf("orphan-agent preview wrong: %+v", preview.Agents)
	}
	if !agentNeeds["orphan-agent"] {
		t.Fatalf("orphan-agent should report needs_setup")
	}

	// Link with adopt for same-name agent and skill.
	w = httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "POST", "/x", map[string]any{
		"source_workspace_id": src,
		"adopt_agents":        []string{"adopt-me"},
		"adopt_skills":        []string{"cv-create"},
	}), "id", tgt))
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}

	// Adopted agent keeps id/history and local secrets; config follows source.
	var adoptedID, adoptedInstr, adoptedEnv string
	if err := testPool.QueryRow(ctx, `SELECT id, instructions, custom_env::text FROM agent WHERE workspace_id = $1 AND name = 'adopt-me'`, tgt).Scan(&adoptedID, &adoptedInstr, &adoptedEnv); err != nil {
		t.Fatal(err)
	}
	if adoptedID != tgtAdoptAgent {
		t.Fatalf("adopt created a new agent instead of keeping id: %s vs %s", adoptedID, tgtAdoptAgent)
	}
	if adoptedInstr != "source instructions" {
		t.Fatalf("adopted agent config not updated from source: %q", adoptedInstr)
	}
	if strings.Contains(adoptedEnv, "SOURCE_SECRET") || !strings.Contains(adoptedEnv, "LOCAL_OWN") {
		t.Fatalf("adopt touched secrets: %s", adoptedEnv)
	}
	var issueAssignee string
	if err := testPool.QueryRow(ctx, `SELECT assignee_id::text FROM issue WHERE id = $1`, issueID).Scan(&issueAssignee); err != nil || issueAssignee != tgtAdoptAgent {
		t.Fatalf("history lost after adopt: %v %s", err, issueAssignee)
	}
	var adoptedMapping string
	if err := testPool.QueryRow(ctx, `SELECT copies->'agent'->>$2 FROM workspace_config_link WHERE workspace_id = $1`, tgt, srcAdoptAgent).Scan(&adoptedMapping); err != nil || adoptedMapping != tgtAdoptAgent {
		t.Fatalf("adopt mapping wrong: %v %s", err, adoptedMapping)
	}

	// Adopted skill follows source content.
	var adoptedSkillContent string
	if err := testPool.QueryRow(ctx, `SELECT content FROM skill WHERE id = $1`, tgtAdoptSkill).Scan(&adoptedSkillContent); err != nil || adoptedSkillContent != "from-source" {
		t.Fatalf("adopted skill not updated: %v %q", err, adoptedSkillContent)
	}
	var skillMapping string
	if err := testPool.QueryRow(ctx, `SELECT copies->'skill'->>$2 FROM workspace_config_link WHERE workspace_id = $1`, tgt, srcAdoptSkill).Scan(&skillMapping); err != nil || skillMapping != tgtAdoptSkill {
		t.Fatalf("adopted skill mapping wrong: %v %s", err, skillMapping)
	}

	// Unbound agent is created with NULL runtime_id and reported unbound.
	var orphanRT *string
	if err := testPool.QueryRow(ctx, `SELECT runtime_id::text FROM agent WHERE workspace_id = $1 AND name = 'orphan-agent'`, tgt).Scan(&orphanRT); err != nil {
		t.Fatalf("orphan copy missing: %v", err)
	}
	if orphanRT != nil {
		t.Fatalf("orphan-agent should be unbound, got runtime %s", *orphanRT)
	}

	// Retried on next runtime registration in the target workspace.
	newTgtRT := linkInsertRuntime(t, tgt, owner, "s4prevonly", "codebuddy")
	syncWorkspaceConfigOnDaemonRegister(ctx, testHandler, parseUUID(tgt))
	var boundRT string
	if err := testPool.QueryRow(ctx, `SELECT runtime_id::text FROM agent WHERE workspace_id = $1 AND name = 'orphan-agent'`, tgt).Scan(&boundRT); err != nil {
		t.Fatal(err)
	}
	if boundRT != newTgtRT {
		t.Fatalf("orphan-agent not bound on runtime registration: got %s want %s", boundRT, newTgtRT)
	}
}

func TestWorkspaceConfigLink_CopyReadOnlyAndUnlink(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")
	dbfx.Exec(t, `UPDATE workspace SET name = 'Source Workspace' WHERE id = $1`, src)

	srcRT := linkInsertRuntime(t, src, owner, "s4guard", "codebuddy")
	linkInsertRuntime(t, tgt, owner, "s4guard", "codebuddy")
	linkInsertSkill(t, src, "locked", "locked content", nil)
	linkInsertAgent(t, src, "locked-agent", linkAgentOpts{RuntimeID: srcRT, OwnerID: owner})

	w := httptest.NewRecorder()
	testHandler.CreateWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "POST", "/x", map[string]any{
		"source_workspace_id": src,
	}), "id", tgt))
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	var copyAgent, copySkill string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'locked-agent'`, tgt).Scan(&copyAgent); err != nil {
		t.Fatal(err)
	}
	if err := testPool.QueryRow(ctx, `SELECT id FROM skill WHERE workspace_id = $1 AND name = 'locked'`, tgt).Scan(&copySkill); err != nil {
		t.Fatal(err)
	}

	guarded := func(next http.Handler) http.Handler { return testHandler.RequireMmxManagedCopyGuard(next) }

	req := withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent, map[string]any{"name": "hacked"}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.UpdateAgent)).ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "managed by Source Workspace") {
		t.Fatalf("agent update on copy: want 409 managed by Source Workspace, got %d %s", w.Code, w.Body.String())
	}
	var agentName string
	testPool.QueryRow(ctx, `SELECT name FROM agent WHERE id = $1`, copyAgent).Scan(&agentName)
	if agentName != "locked-agent" {
		t.Fatalf("copy agent was modified: %s", agentName)
	}

	req = withURLParam(newRequestAs(owner, "POST", "/api/agents/"+copyAgent+"/archive", nil), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.ArchiveAgent)).ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("agent archive on copy: want 409, got %d %s", w.Code, w.Body.String())
	}

	req = withURLParam(newRequestAs(owner, "PUT", "/api/skills/"+copySkill, map[string]any{"description": "hacked"}), "id", copySkill)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.UpdateSkill)).ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "managed by Source Workspace") {
		t.Fatalf("skill update on copy: want 409, got %d %s", w.Code, w.Body.String())
	}
	req = withURLParam(newRequestAs(owner, "DELETE", "/api/skills/"+copySkill, nil), "id", copySkill)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.DeleteSkill)).ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("skill delete on copy: want 409, got %d %s", w.Code, w.Body.String())
	}

	// D3: local secrets setup (env / mcp_config) stays writable on a copy.
	nextCalled := false
	req = withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent+"/env", map[string]any{}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)
	if !nextCalled || w.Code != http.StatusOK {
		t.Fatalf("env setup should pass the guard, got %d", w.Code)
	}
	nextCalled = false
	req = withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent, map[string]any{
		"mcp_config": map[string]any{"mcpServers": map[string]any{}},
	}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)
	if !nextCalled || w.Code != http.StatusOK {
		t.Fatalf("mcp_config-only setup should pass the guard, got %d %s", w.Code, w.Body.String())
	}
	// Mixed body still tries to change readonly fields -> 409.
	req = withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent, map[string]any{
		"name":       "hacked",
		"mcp_config": map[string]any{"mcpServers": map[string]any{}},
	}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.UpdateAgent)).ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("mixed update on copy: want 409, got %d %s", w.Code, w.Body.String())
	}
	// Association writes on a copy are managed too.
	nextCalled = false
	req = withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent+"/skills", map[string]any{"skill_ids": []string{}}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)
	if nextCalled || w.Code != http.StatusConflict {
		t.Fatalf("agent skills write on copy: want 409, got %d", w.Code)
	}

	// Unlink leaves copies in place and editable.
	w = httptest.NewRecorder()
	testHandler.DeleteWorkspaceConfigLink(w, withURLParam(newRequestAs(owner, "DELETE", "/x", nil), "id", tgt))
	if w.Code != http.StatusNoContent {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	var mappingCount int
	testPool.QueryRow(ctx, `SELECT count(*) FROM workspace_config_link WHERE workspace_id = $1`, tgt).Scan(&mappingCount)
	if mappingCount != 0 {
		t.Fatalf("unlink left %d copy mappings", mappingCount)
	}
	var stillAgent, stillSkill int
	testPool.QueryRow(ctx, `SELECT count(*) FROM agent WHERE id = $1`, copyAgent).Scan(&stillAgent)
	testPool.QueryRow(ctx, `SELECT count(*) FROM skill WHERE id = $1`, copySkill).Scan(&stillSkill)
	if stillAgent != 1 || stillSkill != 1 {
		t.Fatalf("unlink removed copies: agent=%d skill=%d", stillAgent, stillSkill)
	}

	req = withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent, map[string]any{"description": "edited locally"}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.UpdateAgent)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("agent edit after unlink: %d %s", w.Code, w.Body.String())
	}
	req = withURLParam(newRequestAs(owner, "PUT", "/api/skills/"+copySkill, map[string]any{"description": "edited locally"}), "id", copySkill)
	req.Header.Set("X-Workspace-ID", tgt)
	w = httptest.NewRecorder()
	guarded(http.HandlerFunc(testHandler.UpdateSkill)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("skill edit after unlink: %d %s", w.Code, w.Body.String())
	}
	var skillDesc string
	testPool.QueryRow(ctx, `SELECT description FROM skill WHERE id = $1`, copySkill).Scan(&skillDesc)
	if skillDesc != "edited locally" {
		t.Fatalf("skill edit not applied after unlink: %s", skillDesc)
	}
	var updateDesc string
	testPool.QueryRow(ctx, `SELECT description FROM agent WHERE id = $1`, copyAgent).Scan(&updateDesc)
	if updateDesc != "edited locally" {
		t.Fatalf("agent edit not applied after unlink: %s", updateDesc)
	}
}

func TestWorkspaceConfigLink_SourceAgentDeletedArchivesCopy(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	srcAgent := linkInsertAgent(t, src, "transient", linkAgentOpts{OwnerID: owner})
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var copyAgent string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'transient'`, tgt).Scan(&copyAgent); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `DELETE FROM agent WHERE id = $1`, srcAgent)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("sync after source delete: %v", err)
	}
	var archivedAt *string
	if err := testPool.QueryRow(ctx, `SELECT archived_at::text FROM agent WHERE id = $1`, copyAgent).Scan(&archivedAt); err != nil {
		t.Fatal(err)
	}
	if archivedAt == nil {
		t.Fatal("copy was not archived when its source agent was deleted")
	}
}

func TestWorkspaceConfigLink_SourceDeletionLeavesEditableCopies(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	linkInsertSkill(t, src, "orphan-skill", "content", nil)
	srcAgent := linkInsertAgent(t, src, "orphan-agent", linkAgentOpts{OwnerID: owner})
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var copyAgent, copySkill string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'orphan-agent'`, tgt).Scan(&copyAgent); err != nil {
		t.Fatal(err)
	}
	if err := testPool.QueryRow(ctx, `SELECT id FROM skill WHERE workspace_id = $1 AND name = 'orphan-skill'`, tgt).Scan(&copySkill); err != nil {
		t.Fatal(err)
	}
	// Source workspace teardown deletes the link and source rows; the copies
	// stay in the target and become editable.
	dbfx.Exec(t, `DELETE FROM workspace_config_link WHERE workspace_id = $1 OR source_workspace_id = $1`, src)
	dbfx.Exec(t, `DELETE FROM agent WHERE id = $1`, srcAgent)
	dbfx.Exec(t, `DELETE FROM skill WHERE workspace_id = $1`, src)
	copyAgentAlive := ""
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE id = $1`, copyAgent).Scan(&copyAgentAlive); err != nil {
		t.Fatalf("copy agent removed on source deletion: %v", err)
	}
	copySkillAlive := ""
	if err := testPool.QueryRow(ctx, `SELECT id FROM skill WHERE id = $1`, copySkill).Scan(&copySkillAlive); err != nil {
		t.Fatalf("copy skill removed on source deletion: %v", err)
	}
	w := httptest.NewRecorder()
	req := withURLParam(newRequestAs(owner, "PUT", "/api/agents/"+copyAgent, map[string]any{"description": "editable"}), "id", copyAgent)
	req.Header.Set("X-Workspace-ID", tgt)
	testHandler.RequireMmxManagedCopyGuard(http.HandlerFunc(testHandler.UpdateAgent)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("agent copy not editable after source deletion: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = withURLParam(newRequestAs(owner, "PUT", "/api/skills/"+copySkill, map[string]any{"description": "editable"}), "id", copySkill)
	req.Header.Set("X-Workspace-ID", tgt)
	testHandler.RequireMmxManagedCopyGuard(http.HandlerFunc(testHandler.UpdateSkill)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("skill copy not editable after source deletion: %d %s", w.Code, w.Body.String())
	}
}

func TestWorkspaceConfigLink_SourceChangeEventSyncs(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	linkInsertSkill(t, src, "event-skill", "event content", nil)

	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxSharedConfig, featureflag.Rule{Default: true})
	h := *testHandler
	h.FeatureFlags = featureflag.NewService(provider)
	h.publish(protocol.EventSkillCreated, src, "member", owner, map[string]any{})

	var n int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM skill WHERE workspace_id = $1 AND name = 'event-skill'`, tgt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("source skill event did not sync to linked workspace: copies=%d", n)
	}
	// Agent config update event also syncs.
	srcAgent := linkInsertAgent(t, src, "event-agent", linkAgentOpts{OwnerID: owner, Instructions: "v1"})
	h.publish(protocol.EventAgentStatus, src, "member", owner, map[string]any{"agent": map[string]any{"id": srcAgent}})
	var tgtAgent string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'event-agent'`, tgt).Scan(&tgtAgent); err != nil {
		t.Fatalf("source agent event did not sync: %v", err)
	}
	dbfx.Exec(t, `UPDATE agent SET instructions = 'v2' WHERE id = $1`, srcAgent)
	h.publish(protocol.EventAgentStatus, src, "member", owner, map[string]any{"agent": map[string]any{"id": srcAgent}})
	var instr string
	if err := testPool.QueryRow(ctx, `SELECT instructions FROM agent WHERE id = $1`, tgtAgent).Scan(&instr); err != nil {
		t.Fatal(err)
	}
	if instr != "v2" {
		t.Fatalf("agent update event did not propagate: %q", instr)
	}
}

func TestWorkspaceConfigLink_FlagOffSkipsCopyAndGuard(t *testing.T) {
	ctx := context.Background()
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxSharedConfig, featureflag.Rule{Default: false})
	flags := featureflag.NewService(provider)

	// Guard passes through when the flag is off.
	h := &Handler{FeatureFlags: flags}
	called := false
	w := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/api/agents/"+uuid.NewString(), nil)
	h.RequireMmxManagedCopyGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)
	if !called || w.Code != http.StatusOK {
		t.Fatalf("guard blocked with flag off: %d", w.Code)
	}

	// Sync is a no-op with the flag off.
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")
	linkInsertSkill(t, src, "off-skill", "content", nil)
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	offHandler := &Handler{
		Queries:      testHandler.Queries,
		DB:           testHandler.DB,
		TxStarter:    testHandler.TxStarter,
		FeatureFlags: flags,
	}
	if err := syncWorkspaceConfig(ctx, offHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("off sync: %v", err)
	}
	var n int
	testPool.QueryRow(ctx, `SELECT count(*) FROM skill WHERE workspace_id = $1 AND name = 'off-skill'`, tgt).Scan(&n)
	if n != 0 {
		t.Fatalf("sync copied with flag off: %d", n)
	}
}

func TestWorkspaceConfigLink_RolePlusImplementer(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	var srcRole string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (workspace_id, name, description, runtime_mode, visibility, permission_mode,
			max_concurrent_tasks, owner_id, subtype, tier_role)
		VALUES ($1, 'src-role', 'src-role description', 'local', 'workspace', 'private', 1, $2, 'role', 'engineer')
		RETURNING id
	`, src, owner).Scan(&srcRole); err != nil {
		t.Fatalf("insert source role: %v", err)
	}
	srcImpl := linkInsertAgent(t, src, "src-impl", linkAgentOpts{OwnerID: owner, Visibility: "workspace"})
	if _, err := testPool.Exec(ctx, `UPDATE agent SET implements_role_id = $1 WHERE id = $2`, srcRole, srcImpl); err != nil {
		t.Fatalf("set implements_role_id: %v", err)
	}

	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("sync: %v", err)
	}

	var tgtRole, tgtImpl string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'src-role'`, tgt).Scan(&tgtRole); err != nil {
		t.Fatalf("target role missing: %v", err)
	}
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'src-impl'`, tgt).Scan(&tgtImpl); err != nil {
		t.Fatalf("target implementer missing: %v", err)
	}
	var implRole pgtype.UUID
	if err := testPool.QueryRow(ctx, `SELECT implements_role_id FROM agent WHERE id = $1`, tgtImpl).Scan(&implRole); err != nil {
		t.Fatalf("scan implements_role_id: %v", err)
	}
	if !implRole.Valid || implRole.String() != tgtRole {
		t.Fatalf("implementer role link = %v, want %s", implRole, tgtRole)
	}

	// Skipped role: a same-named role already in target keeps its id and the
	// implementer binds to it.
	src2 := newLinkWorkspace(t, owner, "owner")
	tgt2 := newLinkWorkspace(t, owner, "owner")
	var srcRole2 string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (workspace_id, name, description, runtime_mode, visibility, permission_mode,
			max_concurrent_tasks, owner_id, subtype, tier_role)
		VALUES ($1, 'shared-role', 'd', 'local', 'workspace', 'private', 1, $2, 'role', 'engineer')
		RETURNING id
	`, src2, owner).Scan(&srcRole2); err != nil {
		t.Fatal(err)
	}
	srcImpl2 := linkInsertAgent(t, src2, "impl2", linkAgentOpts{OwnerID: owner, Visibility: "workspace"})
	if _, err := testPool.Exec(ctx, `UPDATE agent SET implements_role_id = $1 WHERE id = $2`, srcRole2, srcImpl2); err != nil {
		t.Fatal(err)
	}
	// pre-existing target role with the same name (skip case)
	var tgtRole2 string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (workspace_id, name, description, runtime_mode, visibility, permission_mode,
			max_concurrent_tasks, owner_id, subtype, tier_role)
		VALUES ($1, 'shared-role', 'd', 'local', 'workspace', 'private', 1, $2, 'role', 'engineer')
		RETURNING id
	`, tgt2, owner).Scan(&tgtRole2); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt2, src2)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src2), parseUUID(tgt2)); err != nil {
		t.Fatalf("sync2: %v", err)
	}
	var tgtImpl2 string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'impl2'`, tgt2).Scan(&tgtImpl2); err != nil {
		t.Fatalf("target impl2 missing: %v", err)
	}
	var implRole2 pgtype.UUID
	if err := testPool.QueryRow(ctx, `SELECT implements_role_id FROM agent WHERE id = $1`, tgtImpl2).Scan(&implRole2); err != nil {
		t.Fatal(err)
	}
	if !implRole2.Valid || implRole2.String() != tgtRole2 {
		t.Fatalf("skipped-role link = %v, want %s", implRole2, tgtRole2)
	}
}

func TestWorkspaceConfigLink_SameNameTierSkillAtSkip(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)

	// --- new agent case ---
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	srcRT := linkInsertRuntime(t, src, owner, "sn-new", "codebuddy")
	_ = linkInsertRuntime(t, tgt, owner, "sn-new", "codebuddy")

	// same-named tier and skill in target (skip scenario, not copied)
	var tgtTier, tgtSkill string
	if err := testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1,'fast',0,'p','m',true) RETURNING id`, tgt).Scan(&tgtTier); err != nil {
		t.Fatal(err)
	}
	tgtSkill = linkInsertSkill(t, tgt, "planner", "target content", nil)

	// source side
	var srcTier string
	if err := testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1,'fast',0,'p','m',true) RETURNING id`, src).Scan(&srcTier); err != nil {
		t.Fatal(err)
	}
	srcSkill := linkInsertSkill(t, src, "planner", "source content", nil)
	srcAgent := linkInsertAgent(t, src, "worker", linkAgentOpts{RuntimeID: srcRT, OwnerID: owner, Visibility: "workspace", UseTiers: true})
	dbfx.Exec(t, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2)`, srcAgent, srcTier)
	dbfx.Exec(t, `INSERT INTO agent_skill (agent_id, skill_id, enabled) VALUES ($1, $2, true)`, srcAgent, srcSkill)

	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("sync new: %v", err)
	}
	var newAgent string
	if err := testPool.QueryRow(ctx, `SELECT id FROM agent WHERE workspace_id = $1 AND name = 'worker'`, tgt).Scan(&newAgent); err != nil {
		t.Fatalf("new agent missing: %v", err)
	}
	// tier bound to target's same-named tier
	var tierCount int
	testPool.QueryRow(ctx, `SELECT count(*) FROM agent_tier WHERE agent_id = $1 AND tier_id = $2`, newAgent, tgtTier).Scan(&tierCount)
	if tierCount != 1 {
		t.Fatalf("new agent missing same-name tier binding: %d", tierCount)
	}
	var skillCount int
	testPool.QueryRow(ctx, `SELECT count(*) FROM agent_skill WHERE agent_id = $1 AND skill_id = $2`, newAgent, tgtSkill).Scan(&skillCount)
	if skillCount != 1 {
		t.Fatalf("new agent missing same-name skill binding: %d", skillCount)
	}

	// --- adopted agent case ---
	src2 := newLinkWorkspace(t, owner, "owner")
	tgt2 := newLinkWorkspace(t, owner, "owner")
	srcRT2 := linkInsertRuntime(t, src2, owner, "sn-adopt", "codebuddy")
	tgtRT2 := linkInsertRuntime(t, tgt2, owner, "sn-adopt", "codebuddy")

	var tgtTier2, tgtSkill2 string
	if err := testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1,'fast',0,'p','m',true) RETURNING id`, tgt2).Scan(&tgtTier2); err != nil {
		t.Fatal(err)
	}
	tgtSkill2 = linkInsertSkill(t, tgt2, "planner", "target content", nil)
	// pre-existing target agent (adopt)
	tgtAgent2 := linkInsertAgent(t, tgt2, "worker", linkAgentOpts{RuntimeID: tgtRT2, OwnerID: owner, Visibility: "workspace", UseTiers: true})

	var srcTier2 string
	if err := testPool.QueryRow(ctx, `INSERT INTO model_tier (workspace_id, name, idx, provider, model, enabled) VALUES ($1,'fast',0,'p','m',true) RETURNING id`, src2).Scan(&srcTier2); err != nil {
		t.Fatal(err)
	}
	srcSkill2 := linkInsertSkill(t, src2, "planner", "source content", nil)
	srcAgent2 := linkInsertAgent(t, src2, "worker", linkAgentOpts{RuntimeID: srcRT2, OwnerID: owner, Visibility: "workspace", UseTiers: true})
	dbfx.Exec(t, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2)`, srcAgent2, srcTier2)
	dbfx.Exec(t, `INSERT INTO agent_skill (agent_id, skill_id, enabled) VALUES ($1, $2, true)`, srcAgent2, srcSkill2)

	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt2, src2)
	opts := syncOptions{AdoptAgents: map[string]bool{"worker": true}, AdoptSkills: map[string]bool{"planner": true}}
	if err := syncWorkspaceConfigWithOptions(ctx, testHandler, parseUUID(src2), parseUUID(tgt2), opts); err != nil {
		t.Fatalf("sync adopt: %v", err)
	}
	// adopted agent keeps id and gains same-name tier/skill binding
	var tierCount2 int
	testPool.QueryRow(ctx, `SELECT count(*) FROM agent_tier WHERE agent_id = $1 AND tier_id = $2`, tgtAgent2, tgtTier2).Scan(&tierCount2)
	if tierCount2 != 1 {
		t.Fatalf("adopted agent missing same-name tier binding: %d", tierCount2)
	}
	var skillCount2 int
	testPool.QueryRow(ctx, `SELECT count(*) FROM agent_skill WHERE agent_id = $1 AND skill_id = $2`, tgtAgent2, tgtSkill2).Scan(&skillCount2)
	if skillCount2 != 1 {
		t.Fatalf("adopted agent missing same-name skill binding: %d", skillCount2)
	}
}

func TestWorkspaceConfigLink_UnarchiveNameTakenStillCommits(t *testing.T) {
	ctx := context.Background()
	owner := newLinkTestUser(t)
	src := newLinkWorkspace(t, owner, "owner")
	tgt := newLinkWorkspace(t, owner, "owner")

	srcAgent := linkInsertAgent(t, src, "worker", linkAgentOpts{OwnerID: owner, Visibility: "workspace"})
	dbfx.Exec(t, `INSERT INTO workspace_config_link (workspace_id, source_workspace_id) VALUES ($1, $2)`, tgt, src)
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("initial sync: %v", err)
	}

	// Archive source -> copy archived.
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now() WHERE id = $1`, srcAgent); err != nil {
		t.Fatal(err)
	}
	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("archive sync: %v", err)
	}

	// Another active agent in target holds the copy's name.
	linkInsertAgent(t, tgt, "worker", linkAgentOpts{OwnerID: owner, Visibility: "workspace"})

	// Restore source.
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = NULL WHERE id = $1`, srcAgent); err != nil {
		t.Fatal(err)
	}
	// Add a skill to verify the rest of the sync commits.
	linkInsertSkill(t, src, "unarchive-skill", "content", nil)

	if err := syncWorkspaceConfig(ctx, testHandler, parseUUID(src), parseUUID(tgt)); err != nil {
		t.Fatalf("restore sync should not fail: %v", err)
	}
	var n int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM skill WHERE workspace_id = $1 AND name = 'unarchive-skill'`, tgt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rest of sync did not commit: skill count=%d", n)
	}
}
