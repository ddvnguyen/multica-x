#!/usr/bin/env node
/**
 * M-963 S1: Split fork-owned locale keys into a dedicated `moct` namespace.
 * 
 * This script:
 * 1. Reads FORK_OWNED_PREFIXES from fork-owned-keys.ts
 * 2. For each locale, extracts fork-owned keys into moct.json
 * 3. Removes fork-owned keys from their original namespaces
 * 4. Updates namespace registration files
 */

import { readFileSync, writeFileSync, existsSync, mkdirSync } from 'fs';
import { join, basename } from 'path';
import { FORK_OWNED_PREFIXES, isForkOwnedKey } from '../../packages/views/locales/fork-owned-keys.ts';

const LOCALES_DIR = join(process.cwd(), 'packages/views/locales');
const MOCT_NAMESPACE = 'moct';

interface JsonBundle {
  [key: string]: unknown;
}

function flattenKeys(obj: unknown, prefix = ''): string[] {
  if (obj === null || typeof obj !== 'object') return [prefix];
  const entries = Object.entries(obj as JsonBundle);
  if (entries.length === 0) return [];
  return entries.flatMap(([k, v]) =>
    flattenKeys(v, prefix ? `${prefix}.${k}` : k),
  );
}

function setNestedKey(obj: JsonBundle, path: string, value: unknown): void {
  const keys = path.split('.');
  let current = obj;
  
  for (let i = 0; i < keys.length - 1; i++) {
    const key = keys[i];
    if (!(key in current) || typeof current[key] !== 'object') {
      current[key] = {};
    }
    current = current[key] as JsonBundle;
  }
  
  current[keys[keys.length - 1]] = value;
}

function deleteNestedKey(obj: JsonBundle, path: string): void {
  const keys = path.split('.');
  let current: JsonBundle | undefined = obj;
  const pathStack: Array<{ obj: JsonBundle; key: string }> = [];
  
  for (const key of keys.slice(0, -1)) {
    if (!current || typeof current[key] !== 'object') return;
    pathStack.push({ obj: current, key });
    current = current[key] as JsonBundle;
  }
  
  if (current) {
    delete current[keys[keys.length - 1]];
    
    // Clean up empty parent objects
    for (let i = pathStack.length - 1; i >= 0; i--) {
      const { obj: parent, key } = pathStack[i];
      if (Object.keys(parent[key] as JsonBundle).length === 0) {
        delete parent[key];
      } else {
        break;
      }
    }
  }
}

function getNestedKey(obj: JsonBundle, path: string): unknown {
  const keys = path.split('.');
  let current: unknown = obj;
  
  for (const key of keys) {
    if (current === null || typeof current !== 'object') return undefined;
    current = (current as JsonBundle)[key];
  }
  
  return current;
}

function processLocale(locale: string): void {
  const localeDir = join(LOCALES_DIR, locale);
  const namespaces = ['agents', 'auth', 'autopilots', 'billing', 'chat', 'common', 'decisions', 'docs', 'editor', 'inbox', 'invite', 'issues', 'labels', 'layout', 'members', 'modals', 'my-issues', 'onboarding', 'projects', 'reports', 'runtimes', 'search', 'settings', 'skills', 'squads', 'ui', 'usage', 'workspace'];
  
  const moctBundle: JsonBundle = {};
  let forkKeyCount = 0;
  
  for (const namespace of namespaces) {
    const namespaceFile = join(localeDir, `${namespace}.json`);
    
    if (!existsSync(namespaceFile)) continue;
    
    const bundle: JsonBundle = JSON.parse(readFileSync(namespaceFile, 'utf8'));
    const allKeys = flattenKeys(bundle);
    
    // Skip if this namespace is entirely fork-owned (decisions, reports)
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
    for (const key of allKeys) {
      if (isForkOwnedKey(namespace, key)) {
        const value = getNestedKey(bundle, key);
        if (value !== undefined) {
          if (!moctBundle[namespace]) {
            moctBundle[namespace] = {};
          }
          setNestedKey(moctBundle[namespace] as JsonBundle, key, value);
          deleteNestedKey(bundle, key);
          forkKeyCount++;
        }
      }
    }
    
    // Write back cleaned namespace
    writeFileSync(namespaceFile, JSON.stringify(bundle, null, 2) + '\n', 'utf8');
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
  
  console.log('M-963 S1: Splitting fork-owned locale keys into moct namespace\n');
  
  for (const locale of locales) {
    processLocale(locale);
  }
  
  console.log('\nDone. Now update namespace registration files to include "moct".');
}

main();