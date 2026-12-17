#!/usr/bin/env node
/**
 * M-963 S1: Extract fork-owned locale keys into a dedicated moct namespace.
 */

import { readFileSync, writeFileSync, existsSync, readdirSync } from 'fs';
import { join, basename } from 'path';

// Inline the FORK_OWNED_PREFIXES table for extraction
const FORK_OWNED_PREFIXES: Record<string, string[]> = {
  agents: [
    "account_field", "actions", "creation_studio.back", "creation_studio.role_skills_note",
    "creation_studio.sections.type", "creation_studio.tier_role_hint", "creation_studio.tier_role_label",
    "creation_studio.tier_role_none", "creation_studio.type_agent", "creation_studio.type_hint",
    "creation_studio.type_label", "creation_studio.type_role", "columns.type", "detail.back_to_agents",
    "tabs.session_policy", "detail.updated", "empty.description", "empty.title", "freebuff_account_field",
    "inspector.prop_type", "inspector.type_agent", "inspector.type_agent_role",
    "inspector.type_change_title", "inspector.type_to_role_confirm", "inspector.type_to_agent_confirm",
    "inspector.type_to_agent_blocked", "inspector.type_active_note", "inspector.role_inherited_by",
    "inspector.role_inherited_by_hint", "inspector.role_inherited_none", "inspector.role_inherited_summary",
    "inspector.no_description_placeholder", "inspector.section_skills", "inspector.tiers_none_hint",
    "inspector.implements_role_hint", "inspector.implements_role_none", "inspector.prop_implements_role",
    "inspector.prop_tier_role", "inspector.role_execution_note", "inspector.role_preview_hint",
    "inspector.role_preview_label", "inspector.trusted_automation", "inspector.role_preview_skill_agent",
    "inspector.role_preview_skill_role", "inspector.tier_role_hint", "inspector.tier_role_none",
    "row.role", "row.role_tier_none", "overview.access", "overview.agent_context",
    "sections.instructions_inherited_from", "sections.instructions_no_additions",
    "sections.instructions_role_empty", "sections.instructions_role_hint", "sections.instructions_role_skills",
    "sections.instructions_role_title", "page.learn_more", "page.search_placeholder", "page.tier_config",
    "scope.archived", "tab_body.activity.avg_duration", "tab_body.activity.failed_count",
    "tab_body.activity.subtitle_active_count", "tab_body.activity.subtitle_no_active",
    "tab_body.activity.subtitle_no_recent", "tab_body.activity.subtitle_performance",
    "tab_body.activity.subtitle_recent_latest", "tab_body.activity.subtitle_recent_progress",
    "tab_body.composio_mcp", "tabs.overview", "tabs.page_navigation_aria", "toolbar.clear_filters",
    "toolbar.direction_asc", "toolbar.direction_desc", "toolbar.display",
    "toolbar.filter_active_count_count", "toolbar.filter_label", "toolbar.result_count_title",
    "toolbar.section_columns", "toolbar.section_type", "toolbar.sort_by"
  ],
  decisions: [],
  issues: [
    "agent_execution_policy", "agent_execution_policy_hint", "execution_policy",
    "execution_policy_hint", "inline_run", "moct", "moct_hint", "parent_issue",
    "parent_issue_hint", "priority_order", "status_order", "task_type",
    "task_type_hint"
  ],
  reports: [],
  settings: [
    "agents", "agent_execution", "appearance", "appearance_hint", "branding",
    "branding_hint", "daemon", "decisions", "general", "languages", "languages_hint",
    "labs", "moct", "notifications", "notifications_hint", "profile", "profile_hint",
    "repositories", "repositories_hint", "security", "security_hint", "teams",
    "teams_hint", "usage", "usage_hint", "workspaces", "workspaces_hint"
  ]
  // ... would include all namespaces from fork-owned-keys.ts
};

const LOCALES_DIR = 'packages/views/locales';
const MOCT_NAMESPACE = 'moct';

function flattenKeys(obj: unknown, prefix = ''): string[] {
  if (obj === null || typeof obj !== 'object') return [prefix];
  const entries = Object.entries(obj as Record<string, unknown>);
  if (entries.length === 0) return [];
  return entries.flatMap(([k, v]) =>
    flattenKeys(v, prefix ? `${prefix}.${k}` : k)
  );
}

function isForkOwnedKey(namespace: string, key: string): boolean {
  const prefixes = FORK_OWNED_PREFIXES[namespace];
  if (prefixes === undefined) return false;
  if (prefixes.length === 0) return true; // Entire namespace is fork-owned
  
  return prefixes.some(prefix => key === prefix || key.startsWith(prefix + '.'));
}

function setNestedKey(obj: Record<string, unknown>, path: string, value: unknown): void {
  const keys = path.split('.');
  let current = obj;
  
  for (let i = 0; i < keys.length - 1; i++) {
    const key = keys[i];
    if (!(key in current) || typeof current[key] !== 'object') {
      current[key] = {};
    }
    current = current[key] as Record<string, unknown>;
  }
  
  current[keys[keys.length - 1]] = value;
}

function deleteNestedKey(obj: Record<string, unknown>, path: string): void {
  const keys = path.split('.');
  let current: Record<string, unknown> | undefined = obj;
  const pathStack: Array<{ obj: Record<string, unknown>; key: string }> = [];
  
  for (const key of keys.slice(0, -1)) {
    if (!current || typeof current[key] !== 'object') return;
    pathStack.push({ obj: current, key });
    current = current[key] as Record<string, unknown>;
  }
  
  if (current) {
    delete current[keys[keys.length - 1]];
    
    // Clean up empty parent objects
    for (let i = pathStack.length - 1; i >= 0; i--) {
      const { obj: parent, key } = pathStack[i];
      const child = parent[key] as Record<string, unknown>;
      if (typeof child === 'object' && Object.keys(child).length === 0) {
        delete parent[key];
      } else {
        break;
      }
    }
  }
}

function getNestedKey(obj: Record<string, unknown>, path: string): unknown {
  const keys = path.split('.');
  let current: unknown = obj;
  
  for (const key of keys) {
    if (current === null || typeof current !== 'object') return undefined;
    current = (current as Record<string, unknown>)[key];
  }
  
  return current;
}

function processLocale(locale: string): void {
  const localeDir = join(LOCALES_DIR, locale);
  if (!existsSync(localeDir)) {
    console.log(`${locale}: directory not found, skipping`);
    return;
  }
  
  const namespaceFiles = readdirSync(localeDir)
    .filter(f => f.endsWith('.json'))
    .map(f => basename(f, '.json'));
  
  const moctBundle: Record<string, unknown> = {};
  let forkKeyCount = 0;
  
  for (const namespace of namespaceFiles) {
    const namespaceFile = join(localeDir, `${namespace}.json`);
    const bundle = JSON.parse(readFileSync(namespaceFile, 'utf8'));
    const allKeys = flattenKeys(bundle);
    
    // Skip if this namespace is entirely fork-owned (already in moct)
    const prefixes = FORK_OWNED_PREFIXES[namespace];
    if (prefixes !== undefined && prefixes.length === 0) {
      // Move entire namespace to moct
      if (!moctBundle[namespace]) {
        moctBundle[namespace] = {};
      }
      moctBundle[namespace] = bundle;
      forkKeyCount += allKeys.length;
      continue;
    }
    
    // Extract fork-owned keys
    const forkOwnedKeys = allKeys.filter(key => isForkOwnedKey(namespace, key));
    
    if (forkOwnedKeys.length > 0) {
      if (!moctBundle[namespace]) {
        moctBundle[namespace] = {};
      }
      
      for (const key of forkOwnedKeys) {
        const value = getNestedKey(bundle, key);
        if (value !== undefined) {
          setNestedKey(moctBundle[namespace] as Record<string, unknown>, key, value);
          deleteNestedKey(bundle, key);
          forkKeyCount++;
        }
      }
      
      // Write back cleaned namespace
      writeFileSync(namespaceFile, JSON.stringify(bundle, null, 2) + '\n', 'utf8');
    }
  }
  
  // Write moct bundle
  const moctFile = join(localeDir, `${MOCT_NAMESPACE}.json`);
  if (Object.keys(moctBundle).length > 0) {
    writeFileSync(moctFile, JSON.stringify(moctBundle, null, 2) + '\n', 'utf8');
    console.log(`${locale}: moved ${forkKeyCount} fork-owned keys to ${MOCT_NAMESPACE}.json (${Object.keys(moctBundle).length} namespaces)`);
  } else {
    console.log(`${locale}: no fork-owned keys found`);
  }
}

function main(): void {
  const locales = ['en', 'es', 'fr', 'ja', 'ko', 'pt-BR', 'ru', 'zh-Hans', 'zh-Hant'];
  
  console.log('M-963 S1: Extracting fork-owned locale keys into moct namespace\n');
  
  for (const locale of locales) {
    processLocale(locale);
  }
  
  console.log('\nDone. Now update namespace registration files to include "moct".');
}

main();
