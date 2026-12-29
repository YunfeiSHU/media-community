import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  CONTRACT_MAPPINGS,
  parseProtoMessages,
  parseTsInterfaces,
  snakeToCamel,
  validateContracts,
} from './check-proto-ts-contract.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '..');

test('snakeToCamel converts protobuf field names to protojson camelCase', () => {
  assert.equal(snakeToCamel('video_id'), 'videoId');
  assert.equal(snakeToCamel('stop_pending_until'), 'stopPendingUntil');
  assert.equal(snakeToCamel('vip_required'), 'vipRequired');
  assert.equal(snakeToCamel('abr_master_hls_url'), 'abrMasterHlsUrl');
});

test('repository proto <-> TS contracts are 100% synchronized', () => {
  const result = validateContracts({ repoRoot });
  assert.equal(result.errors.length, 0, `unexpected drift:\n${result.errors.join('\n')}`);
  assert.equal(result.checkedMessages, CONTRACT_MAPPINGS.length);
  assert.ok(result.checkedFields > 120, `expected >120 checked fields, got ${result.checkedFields}`);
});

test('DT-001 AC-3 reverse verification: unsynced proto field is caught with exact field name', () => {
  const vodProtoRel = 'api/vod/v1/vod.proto';
  const original = fs.readFileSync(path.join(repoRoot, vodProtoRel), 'utf8');
  const injected = original.replace(
    'bool vip_required = 16;',
    'bool vip_required = 16;\n  string unsynced_audit_tag = 99;',
  );
  assert.notEqual(injected, original, 'failed to inject test field into vod.proto');

  const overrides = new Map([[vodProtoRel, injected]]);
  const result = validateContracts({ repoRoot, fileOverrides: overrides });
  assert.equal(result.errors.length, 1);
  assert.match(result.errors[0], /unsynced_audit_tag/);
  assert.match(result.errors[0], /unsyncedAuditTag/);
  assert.match(result.errors[0], /RawVideoAsset/);
});

test('parsers ignore comments and nested blocks accurately', () => {
  const msgs = parseProtoMessages(`
    // message Ignored { string a = 1; }
    message Outer {
      message Inner { string nested_only = 1; }
      string direct_field = 1;
      repeated int64 item_ids = 2;
      map<string, string> meta_map = 3;
    }
  `);
  assert.deepEqual(msgs.get('Outer'), ['direct_field', 'item_ids', 'meta_map']);

  const ts = parseTsInterfaces(`
    export interface Sample {
      // ignoredProp?: string;
      alpha?: string;
      nested?: {
        innerOnly?: number;
      };
      readonly beta: number;
    }
  `);
  assert.deepEqual([...ts.get('Sample')].sort(), ['alpha', 'beta', 'nested']);
});
