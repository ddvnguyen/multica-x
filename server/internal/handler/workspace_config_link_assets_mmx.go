package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// S4 (M-1135): linked workspaces inherit skills and agents as read-only copies
// mapped by source id in workspace_config_link.copies. Secrets (agent env, MCP config,
// custom args, runtime gateway config) are never copied and a later sync never
// overwrites local values. Runtime ids are translated by owner + machine +
// provider / source profile; missing translations leave the copy unbound and
// are retried on the next runtime registration sync.

const (
	mmxCopyKindAgent = "agent"
	mmxCopyKindSkill = "skill"
)

type mmxRowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func loadMMXCopyMap(ctx context.Context, q mmxRowQuerier, ws pgtype.UUID, kind string) (map[string]string, map[string]string, error) {
	srcToTgt := map[string]string{}
	tgtToSrc := map[string]string{}
	var raw []byte
	err := q.QueryRow(ctx, `SELECT COALESCE(copies->$2, '{}'::jsonb) FROM workspace_config_link WHERE workspace_id = $1`, ws, kind).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return srcToTgt, tgtToSrc, nil
		}
		return nil, nil, err
	}
	if err := json.Unmarshal(raw, &srcToTgt); err != nil {
		return nil, nil, err
	}
	for src, tgt := range srcToTgt {
		tgtToSrc[tgt] = src
	}
	return srcToTgt, tgtToSrc, nil
}

func upsertMMXCopy(ctx context.Context, q mmxRowQuerier, ws pgtype.UUID, kind string, sourceID, targetID pgtype.UUID) error {
	_, err := q.Exec(ctx, `
		UPDATE workspace_config_link
		SET copies = jsonb_set(
			jsonb_set(COALESCE(copies, '{}'::jsonb), ARRAY[$2::text], COALESCE(copies->$2, '{}'::jsonb), true),
			ARRAY[$2::text, $3::text], to_jsonb($4::text), true
		), updated_at = now()
		WHERE workspace_id = $1
	`, ws, kind, sourceID.String(), targetID.String())
	return err
}

func deleteMMXCopyBySourceText(ctx context.Context, q mmxRowQuerier, ws pgtype.UUID, kind, sourceID string) error {
	_, err := q.Exec(ctx, `
		UPDATE workspace_config_link
		SET copies = copies #- ARRAY[$2::text, $3::text], updated_at = now()
		WHERE workspace_id = $1 AND copies->$2 ? $3
	`, ws, kind, sourceID)
	return err
}

// ---------------------------------------------------------------------------
// Skills
// ---------------------------------------------------------------------------

type mmxSkillRow struct {
	ID          pgtype.UUID
	Name        string
	Description string
	Content     string
	Config      []byte
	CreatedBy   pgtype.UUID
	Revision    int64
}

func listMMXSkills(ctx context.Context, q mmxRowQuerier, ws pgtype.UUID) ([]mmxSkillRow, error) {
	rows, err := q.Query(ctx, `
		SELECT id, name, description, content, config, created_by, revision
		FROM skill WHERE workspace_id = $1
		ORDER BY created_at ASC, id ASC
	`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mmxSkillRow
	for rows.Next() {
		var r mmxSkillRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &r.Content, &r.Config, &r.CreatedBy, &r.Revision); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func normalizeMMXJSON(raw []byte) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}")
	}
	return raw
}

func syncMMXSkillFiles(ctx context.Context, tx pgx.Tx, sourceSkillID, targetSkillID pgtype.UUID) error {
	type fileRow struct {
		ID      pgtype.UUID
		Path    string
		Content string
	}
	load := func(skillID pgtype.UUID) ([]fileRow, error) {
		rows, err := tx.Query(ctx, `SELECT id, path, content FROM skill_file WHERE skill_id = $1 ORDER BY path ASC`, skillID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []fileRow
		for rows.Next() {
			var f fileRow
			if err := rows.Scan(&f.ID, &f.Path, &f.Content); err != nil {
				return nil, err
			}
			out = append(out, f)
		}
		return out, rows.Err()
	}
	srcFiles, err := load(sourceSkillID)
	if err != nil {
		return err
	}
	tgtFiles, err := load(targetSkillID)
	if err != nil {
		return err
	}
	tgtByPath := map[string]fileRow{}
	for _, f := range tgtFiles {
		tgtByPath[f.Path] = f
	}
	seen := map[string]bool{}
	for _, sf := range srcFiles {
		seen[sf.Path] = true
		if existing, ok := tgtByPath[sf.Path]; ok && existing.Content == sf.Content {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO skill_file (skill_id, path, content)
			VALUES ($1, $2, $3)
			ON CONFLICT (skill_id, path) DO UPDATE
			SET content = EXCLUDED.content, updated_at = now()
		`, targetSkillID, sf.Path, sf.Content); err != nil {
			return err
		}
	}
	for _, tf := range tgtFiles {
		if seen[tf.Path] {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM skill_file WHERE id = $1`, tf.ID); err != nil {
			return err
		}
	}
	return nil
}

func updateMMXSkillIfChanged(ctx context.Context, tx pgx.Tx, existing, src mmxSkillRow, effName string) error {
	cfg := normalizeMMXJSON(src.Config)
	if existing.Name == effName && existing.Description == src.Description && existing.Content == src.Content &&
		bytes.Equal(normalizeMMXJSON(existing.Config), cfg) {
		return nil
	}
	_, err := tx.Exec(ctx, `
		UPDATE skill
		SET name = $1, description = $2, content = $3, config = $4, updated_at = now(), revision = revision + 1
		WHERE id = $5
	`, effName, src.Description, src.Content, cfg, existing.ID)
	return err
}

func createMMXSkill(ctx context.Context, tx pgx.Tx, targetWS pgtype.UUID, src mmxSkillRow) (pgtype.UUID, error) {
	// The query takes the workspace write fence (see LockWorkspaceForDelete).
	created, err := db.New(tx).CreateSkill(ctx, db.CreateSkillParams{
		WorkspaceID: targetWS,
		Name:        src.Name,
		Description: src.Description,
		Content:     src.Content,
		Config:      normalizeMMXJSON(src.Config),
		CreatedBy:   src.CreatedBy,
		Visibility:  "workspace",
		VisibleTo:   []pgtype.UUID{},
	})
	if err != nil {
		return pgtype.UUID{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE skill SET revision = $2 WHERE id = $1`, created.ID, src.Revision)
	return created.ID, err
}

func syncWorkspaceConfigSkills(ctx context.Context, tx pgx.Tx, sourceWS, targetWS pgtype.UUID, opts syncOptions) error {
	src, err := listMMXSkills(ctx, tx, sourceWS)
	if err != nil {
		return err
	}
	tgt, err := listMMXSkills(ctx, tx, targetWS)
	if err != nil {
		return err
	}
	srcToTgt, tgtToSrc, err := loadMMXCopyMap(ctx, tx, targetWS, mmxCopyKindSkill)
	if err != nil {
		return err
	}
	tgtByID := map[string]mmxSkillRow{}
	tgtByName := map[string]mmxSkillRow{}
	for _, t := range tgt {
		tgtByID[t.ID.String()] = t
		tgtByName[strings.ToLower(t.Name)] = t
	}
	for srcID, tgtID := range srcToTgt {
		if _, ok := tgtByID[tgtID]; !ok {
			if err := deleteMMXCopyBySourceText(ctx, tx, targetWS, mmxCopyKindSkill, srcID); err != nil {
				return err
			}
			delete(srcToTgt, srcID)
			delete(tgtToSrc, tgtID)
		}
	}
	for _, s := range src {
		if tgtID, ok := srcToTgt[s.ID.String()]; ok {
			existing := tgtByID[tgtID]
			effName := s.Name
			if !strings.EqualFold(effName, existing.Name) {
				collision := false
				for _, t := range tgt {
					if t.ID.String() == existing.ID.String() {
						continue
					}
					if strings.EqualFold(t.Name, effName) {
						collision = true
						break
					}
				}
				if collision {
					effName = existing.Name
					slog.Warn("sync skills: rename collision, keeping old name", "name", s.Name)
				}
			}
			if err := updateMMXSkillIfChanged(ctx, tx, existing, s, effName); err != nil {
				return err
			}
			if err := syncMMXSkillFiles(ctx, tx, s.ID, existing.ID); err != nil {
				return err
			}
			continue
		}
		if existing, ok := tgtByName[strings.ToLower(s.Name)]; ok {
			if !opts.AdoptSkills[strings.ToLower(s.Name)] {
				continue
			}
			if err := upsertMMXCopy(ctx, tx, targetWS, mmxCopyKindSkill, s.ID, existing.ID); err != nil {
				return err
			}
			srcToTgt[s.ID.String()] = existing.ID.String()
			tgtToSrc[existing.ID.String()] = s.ID.String()
			if err := updateMMXSkillIfChanged(ctx, tx, existing, s, existing.Name); err != nil {
				return err
			}
			if err := syncMMXSkillFiles(ctx, tx, s.ID, existing.ID); err != nil {
				return err
			}
			continue
		}
		newID, err := createMMXSkill(ctx, tx, targetWS, s)
		if err != nil {
			return err
		}
		if err := upsertMMXCopy(ctx, tx, targetWS, mmxCopyKindSkill, s.ID, newID); err != nil {
			return err
		}
		srcToTgt[s.ID.String()] = newID.String()
		tgtToSrc[newID.String()] = s.ID.String()
		if err := syncMMXSkillFiles(ctx, tx, s.ID, newID); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Agents
// ---------------------------------------------------------------------------

const mmxAgentColumns = `id, workspace_id, name, avatar_url, runtime_mode, runtime_id, visibility, permission_mode,
	max_concurrent_tasks, owner_id, description, instructions, model, thinking_level, service_tier,
	tool_details_visibility, use_tiers, role, subtype, tier_role, implements_role_id,
	composio_toolkit_allowlist, disabled_runtime_skills, conversation_starters,
	archived_at, archived_by, custom_env, custom_env_sealed, mcp_config, mcp_config_sealed,
	custom_args, custom_args_sealed`

type mmxAgentRow struct {
	ID                       pgtype.UUID
	WorkspaceID              pgtype.UUID
	Name                     string
	AvatarURL                pgtype.Text
	RuntimeMode              string
	RuntimeID                pgtype.UUID
	Visibility               string
	PermissionMode           string
	MaxConcurrentTasks       int32
	OwnerID                  pgtype.UUID
	Description              string
	Instructions             string
	Model                    pgtype.Text
	ThinkingLevel            pgtype.Text
	ServiceTier              pgtype.Text
	ToolDetailsVisibility    string
	UseTiers                 bool
	Role                     pgtype.Text
	Subtype                  string
	TierRole                 pgtype.Text
	ImplementsRoleID         pgtype.UUID
	ComposioToolkitAllowlist []string
	DisabledRuntimeSkills    []byte
	ConversationStarters     []byte
	ArchivedAt               pgtype.Timestamptz
	ArchivedBy               pgtype.UUID
	CustomEnv                []byte
	CustomEnvSealed          []byte
	McpConfig                []byte
	McpConfigSealed          []byte
	CustomArgs               []byte
	CustomArgsSealed         []byte
}

func (r *mmxAgentRow) scanDest() []any {
	return []any{
		&r.ID, &r.WorkspaceID, &r.Name, &r.AvatarURL, &r.RuntimeMode, &r.RuntimeID,
		&r.Visibility, &r.PermissionMode, &r.MaxConcurrentTasks, &r.OwnerID,
		&r.Description, &r.Instructions, &r.Model, &r.ThinkingLevel, &r.ServiceTier,
		&r.ToolDetailsVisibility, &r.UseTiers, &r.Role, &r.Subtype, &r.TierRole,
		&r.ImplementsRoleID, &r.ComposioToolkitAllowlist, &r.DisabledRuntimeSkills,
		&r.ConversationStarters, &r.ArchivedAt, &r.ArchivedBy, &r.CustomEnv,
		&r.CustomEnvSealed, &r.McpConfig, &r.McpConfigSealed, &r.CustomArgs, &r.CustomArgsSealed,
	}
}

func listMMXAgents(ctx context.Context, q mmxRowQuerier, ws pgtype.UUID) ([]mmxAgentRow, error) {
	rows, err := q.Query(ctx, `SELECT `+mmxAgentColumns+` FROM agent WHERE workspace_id = $1 AND kind = 'user' ORDER BY created_at ASC, id ASC`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mmxAgentRow
	for rows.Next() {
		var r mmxAgentRow
		if err := rows.Scan(r.scanDest()...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type mmxAgentDesired struct {
	Name                     string
	AvatarURL                pgtype.Text
	Description              string
	Instructions             string
	RuntimeMode              string
	RuntimeID                pgtype.UUID
	MaxConcurrentTasks       int32
	Model                    pgtype.Text
	ThinkingLevel            pgtype.Text
	ServiceTier              pgtype.Text
	ToolDetailsVisibility    string
	ConversationStarters     []byte
	ComposioToolkitAllowlist []string
	DisabledRuntimeSkills    []byte
	UseTiers                 bool
	Role                     pgtype.Text
	Subtype                  string
	TierRole                 pgtype.Text
	Visibility               string
	PermissionMode           string
	OwnerID                  pgtype.UUID
}

func normalizeMMXArrayBytes(raw []byte) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("[]")
	}
	return raw
}

func normalizeMMXStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return in
}

func mmxAgentMatches(row mmxAgentRow, d mmxAgentDesired) bool {
	return row.Name == d.Name &&
		row.AvatarURL == d.AvatarURL &&
		row.Description == d.Description &&
		row.Instructions == d.Instructions &&
		row.RuntimeMode == d.RuntimeMode &&
		row.RuntimeID == d.RuntimeID &&
		row.MaxConcurrentTasks == d.MaxConcurrentTasks &&
		row.Model == d.Model &&
		row.ThinkingLevel == d.ThinkingLevel &&
		row.ServiceTier == d.ServiceTier &&
		row.ToolDetailsVisibility == d.ToolDetailsVisibility &&
		bytes.Equal(normalizeMMXArrayBytes(row.ConversationStarters), normalizeMMXArrayBytes(d.ConversationStarters)) &&
		reflect.DeepEqual(normalizeMMXStringSlice(row.ComposioToolkitAllowlist), normalizeMMXStringSlice(d.ComposioToolkitAllowlist)) &&
		bytes.Equal(normalizeMMXArrayBytes(row.DisabledRuntimeSkills), normalizeMMXArrayBytes(d.DisabledRuntimeSkills)) &&
		row.UseTiers == d.UseTiers &&
		row.Role == d.Role &&
		row.Subtype == d.Subtype &&
		row.TierRole == d.TierRole &&
		row.Visibility == d.Visibility &&
		row.PermissionMode == d.PermissionMode &&
		row.OwnerID == d.OwnerID
}

type mmxOwnerResolver struct {
	members  map[string]bool
	fallback pgtype.UUID
}

func loadMMXOwnerResolver(ctx context.Context, q mmxRowQuerier, targetWS pgtype.UUID) (mmxOwnerResolver, error) {
	res := mmxOwnerResolver{members: map[string]bool{}}
	rows, err := q.Query(ctx, `SELECT user_id::text, role FROM member WHERE workspace_id = $1 ORDER BY created_at ASC`, targetWS)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, role string
		if err := rows.Scan(&uid, &role); err != nil {
			return res, err
		}
		res.members[uid] = true
		if role == "owner" && !res.fallback.Valid {
			res.fallback = parseUUID(uid)
		}
	}
	return res, rows.Err()
}

func (r mmxOwnerResolver) resolve(sourceOwner pgtype.UUID) pgtype.UUID {
	if sourceOwner.Valid && r.members[sourceOwner.String()] {
		return sourceOwner
	}
	return r.fallback
}

func mmxAgentHasSecrets(r mmxAgentRow) bool {
	return (len(r.CustomEnv) > 0 && !bytes.Equal(bytes.TrimSpace(r.CustomEnv), []byte("{}"))) ||
		len(r.CustomEnvSealed) > 0 ||
		len(r.McpConfig) > 0 ||
		len(r.McpConfigSealed) > 0
}

func syncMMXAgentInvocationTarget(ctx context.Context, tx pgx.Tx, sourceAgentID, targetAgentID, targetWS pgtype.UUID, permissionMode string) error {
	var hasWorkspaceTarget bool
	if permissionMode == "public_to" {
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM agent_invocation_target
				WHERE agent_id = $1 AND target_type = 'workspace'
			)
		`, sourceAgentID).Scan(&hasWorkspaceTarget); err != nil {
			return err
		}
	}
	if hasWorkspaceTarget {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_invocation_target (agent_id, target_type, target_id, created_by)
			VALUES ($1, 'workspace', $2, NULL)
			ON CONFLICT (agent_id, target_type, target_id) DO NOTHING
		`, targetAgentID, targetWS)
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM agent_invocation_target WHERE agent_id = $1 AND target_type = 'workspace'`, targetAgentID)
	return err
}

func createMMXAgent(ctx context.Context, tx pgx.Tx, targetWS pgtype.UUID, src mmxAgentRow, d mmxAgentDesired) (pgtype.UUID, error) {
	// The query takes the workspace write fence (see LockWorkspaceForDelete).
	// A copy starts with no environment, arguments, MCP config or account.
	created, err := db.New(tx).CreateAgent(ctx, withEmptyAgentSecrets(db.CreateAgentParams{
		WorkspaceID:              targetWS,
		Name:                     d.Name,
		Description:              d.Description,
		AvatarUrl:                d.AvatarURL,
		RuntimeMode:              d.RuntimeMode,
		RuntimeConfig:            []byte("{}"),
		RuntimeID:                d.RuntimeID,
		Visibility:               d.Visibility,
		MaxConcurrentTasks:       d.MaxConcurrentTasks,
		OwnerID:                  d.OwnerID,
		Instructions:             d.Instructions,
		Model:                    d.Model,
		ThinkingLevel:            d.ThinkingLevel,
		ServiceTier:              d.ServiceTier,
		ConversationStarters:     normalizeMMXArrayBytes(d.ConversationStarters),
		ComposioToolkitAllowlist: normalizeMMXStringSlice(d.ComposioToolkitAllowlist),
		PermissionMode:           d.PermissionMode,
		AccountMode:              "default",
		UseTiers:                 pgtype.Bool{Bool: d.UseTiers, Valid: true},
		Subtype:                  d.Subtype,
		TierRole:                 d.TierRole,
	}))
	if err != nil {
		return pgtype.UUID{}, err
	}
	id := created.ID
	if _, err := tx.Exec(ctx, `
		UPDATE agent SET tool_details_visibility = $2, disabled_runtime_skills = $3, role = $4
		WHERE id = $1
	`, id, d.ToolDetailsVisibility, normalizeMMXArrayBytes(d.DisabledRuntimeSkills), d.Role); err != nil {
		return id, err
	}
	if err := syncMMXAgentInvocationTarget(ctx, tx, src.ID, id, targetWS, d.PermissionMode); err != nil {
		return id, err
	}
	return id, nil
}

func updateMMXAgent(ctx context.Context, tx pgx.Tx, targetAgentID pgtype.UUID, d mmxAgentDesired) error {
	_, err := tx.Exec(ctx, `
		UPDATE agent SET
			name = $1, avatar_url = $2, description = $3, instructions = $4,
			runtime_mode = $5, runtime_id = $6, max_concurrent_tasks = $7,
			model = $8, thinking_level = $9, service_tier = $10, tool_details_visibility = $11,
			conversation_starters = $12, composio_toolkit_allowlist = $13, disabled_runtime_skills = $14,
			use_tiers = $15, role = $16, subtype = $17, tier_role = $18,
			visibility = $19, permission_mode = $20, owner_id = $21, updated_at = now()
		WHERE id = $22
	`,
		d.Name, d.AvatarURL, d.Description, d.Instructions,
		d.RuntimeMode, d.RuntimeID, d.MaxConcurrentTasks,
		d.Model, d.ThinkingLevel, d.ServiceTier, d.ToolDetailsVisibility,
		normalizeMMXArrayBytes(d.ConversationStarters), normalizeMMXStringSlice(d.ComposioToolkitAllowlist),
		normalizeMMXArrayBytes(d.DisabledRuntimeSkills),
		d.UseTiers, d.Role, d.Subtype, d.TierRole,
		d.Visibility, d.PermissionMode, d.OwnerID, targetAgentID,
	)
	return err
}

func syncWorkspaceAgents(ctx context.Context, qtx *db.Queries, tx pgx.Tx, sourceWS, targetWS pgtype.UUID, opts syncOptions) error {
	src, err := listMMXAgents(ctx, tx, sourceWS)
	if err != nil {
		return err
	}
	tgt, err := listMMXAgents(ctx, tx, targetWS)
	if err != nil {
		return err
	}
	srcToTgt, tgtToSrc, err := loadMMXCopyMap(ctx, tx, targetWS, mmxCopyKindAgent)
	if err != nil {
		return err
	}
	tgtByID := map[string]mmxAgentRow{}
	tgtActiveByName := map[string]mmxAgentRow{}
	for _, t := range tgt {
		tgtByID[t.ID.String()] = t
		if !t.ArchivedAt.Valid {
			tgtActiveByName[strings.ToLower(t.Name)] = t
		}
	}
	for srcID, tgtID := range srcToTgt {
		if _, ok := tgtByID[tgtID]; !ok {
			if err := deleteMMXCopyBySourceText(ctx, tx, targetWS, mmxCopyKindAgent, srcID); err != nil {
				return err
			}
			delete(srcToTgt, srcID)
			delete(tgtToSrc, tgtID)
		}
	}
	owners, err := loadMMXOwnerResolver(ctx, tx, targetWS)
	if err != nil {
		return err
	}
	srcIDs := map[string]bool{}
	for _, s := range src {
		srcIDs[s.ID.String()] = true
		resolvedOwner := owners.resolve(s.OwnerID)
		translatedRuntime := translateAgentRuntime(ctx, qtx, s.RuntimeID, targetWS)
		baseDesired := func(name string, owner pgtype.UUID) mmxAgentDesired {
			return mmxAgentDesired{
				Name:                     name,
				AvatarURL:                s.AvatarURL,
				Description:              s.Description,
				Instructions:             s.Instructions,
				RuntimeMode:              s.RuntimeMode,
				RuntimeID:                translatedRuntime,
				MaxConcurrentTasks:       s.MaxConcurrentTasks,
				Model:                    s.Model,
				ThinkingLevel:            s.ThinkingLevel,
				ServiceTier:              s.ServiceTier,
				ToolDetailsVisibility:    s.ToolDetailsVisibility,
				ConversationStarters:     s.ConversationStarters,
				ComposioToolkitAllowlist: s.ComposioToolkitAllowlist,
				DisabledRuntimeSkills:    s.DisabledRuntimeSkills,
				UseTiers:                 s.UseTiers,
				Role:                     s.Role,
				Subtype:                  s.Subtype,
				TierRole:                 s.TierRole,
				Visibility:               s.Visibility,
				PermissionMode:           s.PermissionMode,
				OwnerID:                  owner,
			}
		}
		if tgtID, ok := srcToTgt[s.ID.String()]; ok {
			existing := tgtByID[tgtID]
			if s.ArchivedAt.Valid {
				if !existing.ArchivedAt.Valid {
					if _, err := tx.Exec(ctx, `UPDATE agent SET archived_at = now(), updated_at = now() WHERE id = $1`, existing.ID); err != nil {
						return err
					}
				}
				continue
			}
			if existing.ArchivedAt.Valid {
				sp, spErr := tx.Begin(ctx)
				if spErr != nil {
					return spErr
				}
				_, err := sp.Exec(ctx, `UPDATE agent SET archived_at = NULL, archived_by = NULL, updated_at = now() WHERE id = $1`, existing.ID)
				if err != nil {
					_ = sp.Rollback(ctx)
					var pgErr *pgconn.PgError
					if errors.As(err, &pgErr) && pgErr.Code == "23505" {
						slog.Warn("sync agents: cannot unarchive copy, name in use", "agent", s.Name, "error", err)
					} else {
						return err
					}
				} else {
					if err := sp.Commit(ctx); err != nil {
						return err
					}
				}
			}
			effName := s.Name
			if !strings.EqualFold(effName, existing.Name) {
				if other, ok := tgtActiveByName[strings.ToLower(effName)]; ok && other.ID.String() != existing.ID.String() {
					effName = existing.Name
					slog.Warn("sync agents: rename collision, keeping old name", "name", s.Name)
				}
			}
			owner := existing.OwnerID
			if !owner.Valid {
				owner = resolvedOwner
			}
			d := baseDesired(effName, owner)
			if !mmxAgentMatches(existing, d) {
				if err := updateMMXAgent(ctx, tx, existing.ID, d); err != nil {
					return err
				}
			}
			if err := syncMMXAgentInvocationTarget(ctx, tx, s.ID, existing.ID, targetWS, d.PermissionMode); err != nil {
				return err
			}
			if !translatedRuntime.Valid && s.RuntimeID.Valid {
				slog.Warn("sync agents: no matching runtime, agent left unbound", "agent", s.Name, "source_runtime", s.RuntimeID.String())
			}
			continue
		}
		if s.ArchivedAt.Valid {
			continue
		}
		if existing, ok := tgtActiveByName[strings.ToLower(s.Name)]; ok {
			if !opts.AdoptAgents[strings.ToLower(s.Name)] {
				continue
			}
			if err := upsertMMXCopy(ctx, tx, targetWS, mmxCopyKindAgent, s.ID, existing.ID); err != nil {
				return err
			}
			srcToTgt[s.ID.String()] = existing.ID.String()
			tgtToSrc[existing.ID.String()] = s.ID.String()
			owner := existing.OwnerID
			if !owner.Valid {
				owner = resolvedOwner
			}
			d := baseDesired(existing.Name, owner)
			if !mmxAgentMatches(existing, d) {
				if err := updateMMXAgent(ctx, tx, existing.ID, d); err != nil {
					return err
				}
			}
			if err := syncMMXAgentInvocationTarget(ctx, tx, s.ID, existing.ID, targetWS, d.PermissionMode); err != nil {
				return err
			}
			if !translatedRuntime.Valid && s.RuntimeID.Valid {
				slog.Warn("sync agents: no matching runtime, agent left unbound", "agent", s.Name, "source_runtime", s.RuntimeID.String())
			}
			continue
		}
		d := baseDesired(s.Name, resolvedOwner)
		newID, err := createMMXAgent(ctx, tx, targetWS, s, d)
		if err != nil {
			return err
		}
		if err := upsertMMXCopy(ctx, tx, targetWS, mmxCopyKindAgent, s.ID, newID); err != nil {
			return err
		}
		srcToTgt[s.ID.String()] = newID.String()
		tgtToSrc[newID.String()] = s.ID.String()
		if !translatedRuntime.Valid && s.RuntimeID.Valid {
			slog.Warn("sync agents: no matching runtime, agent left unbound", "agent", s.Name, "source_runtime", s.RuntimeID.String())
		}
	}
	// Source agents deleted (row gone): archive their copies.
	for srcID, tgtID := range srcToTgt {
		if srcIDs[srcID] {
			continue
		}
		if existing, ok := tgtByID[tgtID]; ok && !existing.ArchivedAt.Valid {
			if _, err := tx.Exec(ctx, `UPDATE agent SET archived_at = now(), updated_at = now() WHERE id = $1`, existing.ID); err != nil {
				return err
			}
		}
	}

	// Translate implements_role_id (Role links) through the agent copy map in
	// a pass after all agents are mapped: a Role agent can be newer than its
	// implementer. A skipped (same-name) Role is bound to the target's
	// same-named role agent.
	srcAgentByID := map[string]mmxAgentRow{}
	for _, s := range src {
		srcAgentByID[s.ID.String()] = s
	}
	for srcAgentID, tgtAgentIDStr := range srcToTgt {
		srcAg, ok := srcAgentByID[srcAgentID]
		if !ok {
			continue
		}
		tgtRole := pgtype.UUID{}
		if srcAg.ImplementsRoleID.Valid {
			roleSrcID := srcAg.ImplementsRoleID.String()
			if mapped, ok := srcToTgt[roleSrcID]; ok {
				tgtRole = parseUUID(mapped)
			} else if roleSrc, ok := srcAgentByID[roleSrcID]; ok {
				for _, t := range tgt {
					if !t.ArchivedAt.Valid && strings.EqualFold(t.Name, roleSrc.Name) && t.Subtype == "role" {
						tgtRole = t.ID
						break
					}
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE agent SET implements_role_id = $1, updated_at = now() WHERE id = $2`, tgtRole, parseUUID(tgtAgentIDStr)); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Agent associations: tiers and skills
// ---------------------------------------------------------------------------

func syncWorkspaceAgentAssociations(ctx context.Context, tx pgx.Tx, sourceWS, targetWS pgtype.UUID) error {
	agentSrcToTgt, _, err := loadMMXCopyMap(ctx, tx, targetWS, mmxCopyKindAgent)
	if err != nil {
		return err
	}
	if len(agentSrcToTgt) == 0 {
		return nil
	}
	// source tier id -> target tier id (copied tiers carry source_tier_id)
	tierSrcToTgt := map[string]pgtype.UUID{}
	tierRows, err := tx.Query(ctx, `SELECT source_tier_id::text, id FROM model_tier WHERE workspace_id = $1 AND source_tier_id IS NOT NULL`, targetWS)
	if err != nil {
		return err
	}
	for tierRows.Next() {
		var src string
		var id pgtype.UUID
		if err := tierRows.Scan(&src, &id); err != nil {
			tierRows.Close()
			return err
		}
		tierSrcToTgt[src] = id
	}
	tierRows.Close()
	if err := tierRows.Err(); err != nil {
		return err
	}
	// source tier id -> name, and target tier name -> id (for skipped/same-name
	// tiers that are not in the copy map).
	srcTierName := map[string]string{}
	srcTierRows, err := tx.Query(ctx, `SELECT id::text, name FROM model_tier WHERE workspace_id = $1`, sourceWS)
	if err != nil {
		return err
	}
	for srcTierRows.Next() {
		var id, name string
		if err := srcTierRows.Scan(&id, &name); err != nil {
			srcTierRows.Close()
			return err
		}
		srcTierName[id] = name
	}
	srcTierRows.Close()
	if err := srcTierRows.Err(); err != nil {
		return err
	}
	tgtTierByName := map[string]string{}
	tgtTierRows, err := tx.Query(ctx, `SELECT id::text, name FROM model_tier WHERE workspace_id = $1`, targetWS)
	if err != nil {
		return err
	}
	for tgtTierRows.Next() {
		var id, name string
		if err := tgtTierRows.Scan(&id, &name); err != nil {
			tgtTierRows.Close()
			return err
		}
		tgtTierByName[strings.ToLower(name)] = id
	}
	tgtTierRows.Close()
	if err := tgtTierRows.Err(); err != nil {
		return err
	}
	skillSrcToTgt, _, err := loadMMXCopyMap(ctx, tx, targetWS, mmxCopyKindSkill)
	if err != nil {
		return err
	}
	srcSkillsList, err := listMMXSkills(ctx, tx, sourceWS)
	if err != nil {
		return err
	}
	tgtSkillsList, err := listMMXSkills(ctx, tx, targetWS)
	if err != nil {
		return err
	}
	srcSkillName := map[string]string{}
	for _, s := range srcSkillsList {
		srcSkillName[s.ID.String()] = s.Name
	}
	tgtSkillByName := map[string]string{}
	for _, s := range tgtSkillsList {
		tgtSkillByName[strings.ToLower(s.Name)] = s.ID.String()
	}
	for srcAgentID, tgtAgentIDStr := range agentSrcToTgt {
		tgtAgentID := parseUUID(tgtAgentIDStr)
		srcAgentUUID := parseUUID(srcAgentID)

		// agent_tier
		desiredTiers := map[string]pgtype.UUID{}
		rows, err := tx.Query(ctx, `SELECT tier_id::text FROM agent_tier WHERE agent_id = $1`, srcAgentUUID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var srcTier string
			if err := rows.Scan(&srcTier); err != nil {
				rows.Close()
				return err
			}
			if tgtTier, ok := tierSrcToTgt[srcTier]; ok {
				desiredTiers[tgtTier.String()] = tgtTier
			} else if name, ok := srcTierName[srcTier]; ok {
				if tgtID, ok := tgtTierByName[strings.ToLower(name)]; ok {
					tid := parseUUID(tgtID)
					desiredTiers[tid.String()] = tid
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		currentTiers := map[string]bool{}
		rows, err = tx.Query(ctx, `SELECT tier_id::text FROM agent_tier WHERE agent_id = $1`, tgtAgentID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			currentTiers[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for idStr := range currentTiers {
			if _, keep := desiredTiers[idStr]; !keep {
				if _, err := tx.Exec(ctx, `DELETE FROM agent_tier WHERE agent_id = $1 AND tier_id = $2`, tgtAgentID, parseUUID(idStr)); err != nil {
					return err
				}
			}
		}
		for idStr, id := range desiredTiers {
			if currentTiers[idStr] {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tgtAgentID, id); err != nil {
				return err
			}
		}

		// agent_skill + load mode
		type srcSkillLink struct {
			tgtSkill pgtype.UUID
			enabled  bool
		}
		desiredSkills := map[string]srcSkillLink{}
		rows, err = tx.Query(ctx, `SELECT skill_id::text, enabled FROM agent_skill WHERE agent_id = $1`, srcAgentUUID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var srcSkill string
			var enabled bool
			if err := rows.Scan(&srcSkill, &enabled); err != nil {
				rows.Close()
				return err
			}
			if tgtSkillStr, ok := skillSrcToTgt[srcSkill]; ok {
				tgtSkill := parseUUID(tgtSkillStr)
				desiredSkills[tgtSkill.String()] = srcSkillLink{tgtSkill: tgtSkill, enabled: enabled}
			} else if name, ok := srcSkillName[srcSkill]; ok {
				if tgtSkillStr, ok := tgtSkillByName[strings.ToLower(name)]; ok {
					tgtSkill := parseUUID(tgtSkillStr)
					desiredSkills[tgtSkill.String()] = srcSkillLink{tgtSkill: tgtSkill, enabled: enabled}
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		currentSkillEnabled := map[string]bool{}
		rows, err = tx.Query(ctx, `SELECT skill_id::text, enabled FROM agent_skill WHERE agent_id = $1`, tgtAgentID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var enabled bool
			if err := rows.Scan(&id, &enabled); err != nil {
				rows.Close()
				return err
			}
			currentSkillEnabled[id] = enabled
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for idStr := range currentSkillEnabled {
			if _, keep := desiredSkills[idStr]; !keep {
				if _, err := tx.Exec(ctx, `DELETE FROM agent_skill WHERE agent_id = $1 AND skill_id = $2`, tgtAgentID, parseUUID(idStr)); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `DELETE FROM mmx_agent_skill_load_mode WHERE agent_id = $1 AND skill_id = $2`, tgtAgentID, parseUUID(idStr)); err != nil {
					return err
				}
			}
		}
		for idStr, link := range desiredSkills {
			if curEnabled, ok := currentSkillEnabled[idStr]; ok {
				if curEnabled != link.enabled {
					if _, err := tx.Exec(ctx, `UPDATE agent_skill SET enabled = $3 WHERE agent_id = $1 AND skill_id = $2`, tgtAgentID, link.tgtSkill, link.enabled); err != nil {
						return err
					}
				}
			} else {
				if _, err := tx.Exec(ctx, `INSERT INTO agent_skill (agent_id, skill_id, enabled) VALUES ($1, $2, $3) ON CONFLICT (agent_id, skill_id) DO UPDATE SET enabled = EXCLUDED.enabled`, tgtAgentID, link.tgtSkill, link.enabled); err != nil {
					return err
				}
			}
		}
		// Mirror load mode rows for mapped skills.
		loadModes := map[string]string{}
		rows, err = tx.Query(ctx, `SELECT skill_id::text, load_mode FROM mmx_agent_skill_load_mode WHERE agent_id = $1`, srcAgentUUID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var srcSkill, mode string
			if err := rows.Scan(&srcSkill, &mode); err != nil {
				rows.Close()
				return err
			}
			if tgtSkill, ok := skillSrcToTgt[srcSkill]; ok {
				loadModes[tgtSkill] = mode
			} else if name, ok := srcSkillName[srcSkill]; ok {
				if tgtSkill, ok := tgtSkillByName[strings.ToLower(name)]; ok {
					loadModes[tgtSkill] = mode
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		currentModes := map[string]string{}
		rows, err = tx.Query(ctx, `SELECT skill_id::text, load_mode FROM mmx_agent_skill_load_mode WHERE agent_id = $1`, tgtAgentID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, mode string
			if err := rows.Scan(&id, &mode); err != nil {
				rows.Close()
				return err
			}
			currentModes[id] = mode
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for idStr := range currentModes {
			if _, keep := loadModes[idStr]; !keep {
				if _, err := tx.Exec(ctx, `DELETE FROM mmx_agent_skill_load_mode WHERE agent_id = $1 AND skill_id = $2`, tgtAgentID, parseUUID(idStr)); err != nil {
					return err
				}
			}
		}
		for idStr, mode := range loadModes {
			if currentModes[idStr] == mode {
				continue
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO mmx_agent_skill_load_mode (agent_id, skill_id, load_mode)
				VALUES ($1, $2, $3)
				ON CONFLICT (agent_id, skill_id) DO UPDATE SET load_mode = EXCLUDED.load_mode
			`, tgtAgentID, parseUUID(idStr), mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// syncWorkspaceConfigAssets runs the S4 skills/agents/associations part of the
// sync inside the caller's transaction.
func syncWorkspaceConfigAssets(ctx context.Context, qtx *db.Queries, tx pgx.Tx, sourceWS, targetWS pgtype.UUID, opts syncOptions) error {
	if err := syncWorkspaceConfigSkills(ctx, tx, sourceWS, targetWS, opts); err != nil {
		slog.Warn("sync skills failed", "error", err)
		return err
	}
	if err := syncWorkspaceAgents(ctx, qtx, tx, sourceWS, targetWS, opts); err != nil {
		slog.Warn("sync agents failed", "error", err)
		return err
	}
	if err := syncWorkspaceAgentAssociations(ctx, tx, sourceWS, targetWS); err != nil {
		slog.Warn("sync agent associations failed", "error", err)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// Preview (create / adopt / skip / no runtime)
// ---------------------------------------------------------------------------

func previewWorkspaceConfigAssets(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) ([]workspaceConfigPreviewSkill, []workspaceConfigPreviewAgent, error) {
	skillsOut := []workspaceConfigPreviewSkill{}
	agentsOut := []workspaceConfigPreviewAgent{}

	srcSkills, err := listMMXSkills(ctx, h.DB, sourceWS)
	if err != nil {
		return nil, nil, err
	}
	tgtSkills, err := listMMXSkills(ctx, h.DB, targetWS)
	if err != nil {
		return nil, nil, err
	}
	skillMap, _, err := loadMMXCopyMap(ctx, h.DB, targetWS, mmxCopyKindSkill)
	if err != nil {
		return nil, nil, err
	}
	tgtSkillByID := map[string]mmxSkillRow{}
	tgtSkillByName := map[string]mmxSkillRow{}
	for _, t := range tgtSkills {
		tgtSkillByID[t.ID.String()] = t
		tgtSkillByName[strings.ToLower(t.Name)] = t
	}
	for _, s := range srcSkills {
		if tgtID, ok := skillMap[s.ID.String()]; ok {
			if _, ok := tgtSkillByID[tgtID]; ok {
				skillsOut = append(skillsOut, workspaceConfigPreviewSkill{Name: s.Name, Action: "update", Adoptable: false})
				continue
			}
		}
		if _, ok := tgtSkillByName[strings.ToLower(s.Name)]; ok {
			skillsOut = append(skillsOut, workspaceConfigPreviewSkill{Name: s.Name, Action: "skip", Adoptable: true})
			continue
		}
		skillsOut = append(skillsOut, workspaceConfigPreviewSkill{Name: s.Name, Action: "create", Adoptable: false})
	}

	srcAgents, err := listMMXAgents(ctx, h.DB, sourceWS)
	if err != nil {
		return nil, nil, err
	}
	tgtAgents, err := listMMXAgents(ctx, h.DB, targetWS)
	if err != nil {
		return nil, nil, err
	}
	agentMap, _, err := loadMMXCopyMap(ctx, h.DB, targetWS, mmxCopyKindAgent)
	if err != nil {
		return nil, nil, err
	}
	tgtAgentByID := map[string]mmxAgentRow{}
	tgtAgentByName := map[string]mmxAgentRow{}
	for _, t := range tgtAgents {
		tgtAgentByID[t.ID.String()] = t
		if !t.ArchivedAt.Valid {
			tgtAgentByName[strings.ToLower(t.Name)] = t
		}
	}
	for _, s := range srcAgents {
		if s.ArchivedAt.Valid {
			continue
		}
		sourceHasSecrets := mmxAgentHasSecrets(s)
		runtimeBound := true
		if s.RuntimeID.Valid {
			if rt := translateAgentRuntime(ctx, h.Queries, s.RuntimeID, targetWS); !rt.Valid {
				runtimeBound = false
			}
		}
		if tgtID, ok := agentMap[s.ID.String()]; ok {
			if existing, ok := tgtAgentByID[tgtID]; ok {
				needsSetup := sourceHasSecrets && !mmxAgentHasSecrets(existing)
				agentsOut = append(agentsOut, workspaceConfigPreviewAgent{
					Name: s.Name, Action: "update", Adoptable: false, RuntimeBound: runtimeBound, NeedsSetup: needsSetup,
				})
				continue
			}
		}
		if existing, ok := tgtAgentByName[strings.ToLower(s.Name)]; ok {
			needsSetup := sourceHasSecrets && !mmxAgentHasSecrets(existing)
			agentsOut = append(agentsOut, workspaceConfigPreviewAgent{
				Name: s.Name, Action: "skip", Adoptable: true, RuntimeBound: runtimeBound, NeedsSetup: needsSetup,
			})
			continue
		}
		action := "create"
		if !runtimeBound {
			action = "no_runtime"
		}
		agentsOut = append(agentsOut, workspaceConfigPreviewAgent{
			Name: s.Name, Action: action, Adoptable: false, RuntimeBound: runtimeBound, NeedsSetup: sourceHasSecrets,
		})
	}
	return skillsOut, agentsOut, nil
}

// ---------------------------------------------------------------------------
// Read-only guard (409 "managed by <source>") and needs-setup marker
// ---------------------------------------------------------------------------

func mmxManagedCopyTarget(method, path string) (kind, id string, ok bool) {
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return "", "", false
	}
	const agentPrefix = "/api/agents/"
	const skillPrefix = "/api/skills/"
	if strings.HasPrefix(path, agentPrefix) {
		rest := strings.TrimPrefix(path, agentPrefix)
		parts := strings.Split(rest, "/")
		if len(parts) == 0 || parts[0] == "" {
			return "", "", false
		}
		id = parts[0]
		sub := ""
		if len(parts) > 1 {
			sub = strings.Join(parts[1:], "/")
		}
		sub = strings.TrimSuffix(sub, "/")
		// Local secrets setup stays writable on a managed copy (D3).
		if sub == "env" || sub == "mcp-servers" || strings.HasPrefix(sub, "mcp-servers/") {
			return "", "", false
		}
		// Operational routes that do not change the copied configuration.
		if sub == "cancel-tasks" || sub == "tokens" || strings.HasPrefix(sub, "tokens/") {
			return "", "", false
		}
		switch {
		case sub == "" && method == http.MethodPut:
			return mmxCopyKindAgent, id, true
		case (sub == "archive" || sub == "restore") && method == http.MethodPost:
			return mmxCopyKindAgent, id, true
		case sub == "skills" || sub == "skills/add" || strings.HasPrefix(sub, "skills/"):
			return mmxCopyKindAgent, id, true
		case sub == "runtime-skills/enabled" || sub == "apps":
			return mmxCopyKindAgent, id, true
		case sub == "labels" || strings.HasPrefix(sub, "labels/"):
			return mmxCopyKindAgent, id, true
		}
		return "", "", false
	}
	if strings.HasPrefix(path, skillPrefix) {
		rest := strings.TrimPrefix(path, skillPrefix)
		parts := strings.Split(rest, "/")
		if len(parts) == 0 || parts[0] == "" {
			return "", "", false
		}
		return mmxCopyKindSkill, parts[0], true
	}
	return "", "", false
}

// mmxLocalSecretsOnlyUpdate allows PUT /api/agents/{id} when the body only
// carries mcp_config: local MCP setup stays writable on a managed copy (D3).
func mmxLocalSecretsOnlyUpdate(r *http.Request, kind string, hasSubpath bool) bool {
	if kind != mmxCopyKindAgent || r.Method != http.MethodPut || hasSubpath {
		return false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		// Let the handler return its normal 400 for malformed JSON.
		return true
	}
	if len(fields) == 0 {
		return false
	}
	for k := range fields {
		if k != "mcp_config" {
			return false
		}
	}
	return true
}

// RequireMmxManagedCopyGuard refuses API writes to inherited copies with 409
// "managed by <source>" while the link and source row still exist.
func (h *Handler) RequireMmxManagedCopyGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !featureflags.MmxSharedConfigEnabled(r.Context(), h.FeatureFlags) {
			next.ServeHTTP(w, r)
			return
		}
		kind, id, ok := mmxManagedCopyTarget(r.Method, r.URL.Path)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		if mmxLocalSecretsOnlyUpdate(r, kind, strings.TrimPrefix(r.URL.Path, "/api/agents/"+id) != "") {
			next.ServeHTTP(w, r)
			return
		}
		// Skip non-UUID ids (e.g. /api/skills/import) so we do not log a
		// warning on every call and do not attempt a uuid cast.
		parsedID, err := util.ParseUUID(id)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		var sourceName string
		table := "agent"
		if kind == mmxCopyKindSkill {
			table = "skill"
		}
		// Require membership of the copy's workspace before revealing the
		// source workspace name, so a caller who only knows a copy UUID cannot
		// learn the source workspace name.
		uidStr := requestUserID(r)
		uid, uidErr := util.ParseUUID(uidStr)
		if uidStr == "" || uidErr != nil {
			next.ServeHTTP(w, r)
			return
		}
		query := `
			SELECT ws.name
			FROM ` + table + ` t
			JOIN workspace_config_link l ON l.workspace_id = t.workspace_id
			JOIN workspace ws ON ws.id = l.source_workspace_id
			JOIN LATERAL jsonb_each_text(COALESCE(l.copies->'` + kind + `', '{}'::jsonb)) e(src, tgt) ON e.tgt = t.id::text
			JOIN ` + table + ` s ON s.id = e.src::uuid AND s.workspace_id = l.source_workspace_id
			WHERE t.id = $1::uuid
		`
		args := []any{parsedID}
		query += ` AND EXISTS (SELECT 1 FROM member m WHERE m.workspace_id = t.workspace_id AND m.user_id = $2::uuid)`
		args = append(args, uid)
		query += ` LIMIT 1`
		err = h.DB.QueryRow(r.Context(), query, args...).Scan(&sourceName)
		if err == nil {
			writeError(w, http.StatusConflict, "managed by "+sourceName)
			return
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("managed copy guard lookup failed", "error", err, "kind", kind, "id", id)
		}
		next.ServeHTTP(w, r)
	})
}

// mmxNeedsSetupByAgent returns the ids of managed agent copies that still
// need local secrets set (D3), for the agent list response.
func (h *Handler) mmxNeedsSetupByAgent(ctx context.Context, ids []pgtype.UUID) map[string]bool {
	out := map[string]bool{}
	if len(ids) == 0 || h.DB == nil {
		return out
	}
	strs := make([]string, 0, len(ids))
	for _, id := range ids {
		strs = append(strs, id.String())
	}
	rows, err := h.DB.Query(ctx, `
		SELECT t.id::text
		FROM agent t
		JOIN workspace_config_link l ON l.workspace_id = t.workspace_id
		JOIN LATERAL jsonb_each_text(COALESCE(l.copies->'agent', '{}'::jsonb)) e(src, tgt) ON e.tgt = t.id::text
		JOIN agent s ON s.id = e.src::uuid AND s.workspace_id = l.source_workspace_id
		WHERE t.id::text = ANY($1)
		  AND t.subtype <> 'external'
		  AND (COALESCE(s.custom_env, '{}'::jsonb) <> '{}'::jsonb
		       OR s.custom_env_sealed IS NOT NULL
		       OR s.mcp_config IS NOT NULL
		       OR s.mcp_config_sealed IS NOT NULL)
		  AND (COALESCE(t.custom_env, '{}'::jsonb) = '{}'::jsonb
		       AND t.custom_env_sealed IS NULL
		       AND t.mcp_config IS NULL
		       AND t.mcp_config_sealed IS NULL)
	`, strs)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			out[id] = true
		}
	}
	return out
}

// mmxAfterPublish syncs linked workspaces when the source's agents or skills
// change. It is wired from Handler.publish in one line.
func (h *Handler) mmxAfterPublish(eventType, workspaceID string, payload any) {
	if h.FeatureFlags == nil || h.Queries == nil || h.DB == nil {
		return
	}
	if !featureflags.MmxSharedConfigEnabled(context.Background(), h.FeatureFlags) {
		return
	}
	switch eventType {
	case protocol.EventAgentCreated, protocol.EventAgentArchived, protocol.EventAgentRestored,
		protocol.EventSkillCreated, protocol.EventSkillUpdated, protocol.EventSkillDeleted:
	case protocol.EventAgentStatus:
		fields, ok := payload.(map[string]any)
		if !ok {
			return
		}
		_, hasAgent := fields["agent"]
		_, hasSkills := fields["skills"]
		if !hasAgent && !hasSkills {
			return
		}
	default:
		return
	}
	ws := parseUUID(workspaceID)
	if !ws.Valid {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	syncLinkedWorkspaces(ctx, h, ws)
}

// mmxAgentNeedsSetup reports whether a managed agent copy expects local
// secrets the source had (D3) and still has none set locally.
func (h *Handler) mmxAgentNeedsSetup(ctx context.Context, agentID pgtype.UUID) bool {
	var needs bool
	err := h.DB.QueryRow(ctx, `
		SELECT
			(COALESCE(s.custom_env, '{}'::jsonb) <> '{}'::jsonb
			 OR s.custom_env_sealed IS NOT NULL
			 OR s.mcp_config IS NOT NULL
			 OR s.mcp_config_sealed IS NOT NULL)
			AND
			(COALESCE(t.custom_env, '{}'::jsonb) = '{}'::jsonb
			 AND t.custom_env_sealed IS NULL
			 AND t.mcp_config IS NULL
			 AND t.mcp_config_sealed IS NULL)
		FROM agent t
		JOIN workspace_config_link l ON l.workspace_id = t.workspace_id
		JOIN LATERAL jsonb_each_text(COALESCE(l.copies->'agent', '{}'::jsonb)) e(src, tgt) ON e.tgt = t.id::text
		JOIN agent s ON s.id = e.src::uuid AND s.workspace_id = l.source_workspace_id
		WHERE t.id = $1
		  AND t.subtype <> 'external'
		LIMIT 1
	`, agentID).Scan(&needs)
	if err != nil {
		return false
	}
	return needs
}
