#!/usr/bin/env node
/**
 * Proto <-> TypeScript wire contract consistency checker (REQ-12.1 / DT-001).
 *
 * Verifies that every field declared on mapped Protobuf messages in `api/**\/*.proto`
 * has a matching field in the corresponding hand-maintained TypeScript wire
 * interface (`web/apps/portal/src/lib/types.ts` or `api.ts`).
 */

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const DEFAULT_REPO_ROOT = path.resolve(__dirname, '..');

/** Convert protobuf snake_case field name to protojson camelCase name. */
export function snakeToCamel(name) {
  return name.replace(/_([a-z0-9])/g, (_, ch) => ch.toUpperCase());
}

/**
 * Parse top-level `message <Name> { ... }` blocks from a `.proto` file and
 * return Map<messageName, string[]> of declared snake_case field names.
 */
export function parseProtoMessages(source) {
  const cleaned = source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/.*$/gm, '');

  const messages = new Map();
  const headerRe = /\bmessage\s+([A-Za-z_][A-Za-z0-9_]*)\s*\{/g;
  let match;
  while ((match = headerRe.exec(cleaned)) !== null) {
    const name = match[1];
    let depth = 1;
    let i = match.index + match[0].length;
    const bodyStart = i;
    while (i < cleaned.length && depth > 0) {
      if (cleaned[i] === '{') depth++;
      else if (cleaned[i] === '}') depth--;
      i++;
    }
    const body = cleaned.slice(bodyStart, i - 1);
    const fields = extractProtoMessageFields(body);
    messages.set(name, fields);
    headerRe.lastIndex = i;
  }
  return messages;
}

function extractProtoMessageFields(body) {
  const fields = [];
  // Remove nested message/enum blocks so we only inspect direct fields.
  let stripped = '';
  let depth = 0;
  for (let i = 0; i < body.length; i++) {
    const ch = body[i];
    if (ch === '{') {
      depth++;
      continue;
    }
    if (ch === '}') {
      depth = Math.max(0, depth - 1);
      if (depth === 0) stripped += ';';
      continue;
    }
    if (depth === 0) {
      stripped += ch;
    }
  }
  for (const rawLine of stripped.split(';')) {
    const line = rawLine.trim();
    if (!line) continue;
    if (/^(reserved|option|extensions|oneof|message|enum)\b/.test(line)) continue;
    // Standard field: [repeated|optional] <type> <field_name> = <number> [options]
    // Map field: map<K, V> <field_name> = <number> [options]
    const fieldMatch = line.match(
      /^(?:(?:repeated|optional)\s+)?(?:map\s*<[^>]+>|[A-Za-z0-9_.]+)\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*\d+/,
    );
    if (fieldMatch) {
      fields.push(fieldMatch[1]);
    }
  }
  return fields;
}

/**
 * Parse `export interface <Name> { ... }` blocks from a `.ts` file and return
 * Map<interfaceName, Set<string>> of top-level property names.
 */
export function parseTsInterfaces(source) {
  const cleaned = source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/.*$/gm, '');

  const interfaces = new Map();
  const headerRe = /\bexport\s+interface\s+([A-Za-z_][A-Za-z0-9_]*)(?:\s+extends\s+[^{]+)?\s*\{/g;
  let match;
  while ((match = headerRe.exec(cleaned)) !== null) {
    const name = match[1];
    let depth = 1;
    let i = match.index + match[0].length;
    const bodyStart = i;
    while (i < cleaned.length && depth > 0) {
      if (cleaned[i] === '{') depth++;
      else if (cleaned[i] === '}') depth--;
      i++;
    }
    const body = cleaned.slice(bodyStart, i - 1);
    const props = extractTsTopLevelProps(body);
    interfaces.set(name, props);
    headerRe.lastIndex = i;
  }
  return interfaces;
}

function extractTsTopLevelProps(body) {
  const props = new Set();
  let stripped = '';
  let depth = 0;
  for (let i = 0; i < body.length; i++) {
    const ch = body[i];
    if (ch === '{') {
      depth++;
      stripped += ' ';
      continue;
    }
    if (ch === '}') {
      depth = Math.max(0, depth - 1);
      stripped += ';';
      continue;
    }
    if (depth === 0) {
      stripped += ch;
    }
  }
  for (const rawLine of stripped.split(/[;\n]/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const propMatch = line.match(/^(?:readonly\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\??\s*:/);
    if (propMatch) {
      props.add(propMatch[1]);
    }
  }
  return props;
}

/**
 * Authoritative mapping between Protobuf wire messages and Portal TS interfaces.
 * `wireCase: 'camel'` expects protojson camelCase; `'snake'` expects raw snake_case.
 */
export const CONTRACT_MAPPINGS = [
  // BFF responses -> types.ts
  { proto: 'api/bff/web/v1/bff.proto', message: 'CreateVodUploadResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawCreateVodUploadResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'CompleteVodUploadResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawCompleteVodUploadResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'SignVodUploadPartsResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawSignVodUploadPartsResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ListVodUploadPartsResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawListVodUploadPartsResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'AbortVodUploadResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawAbortVodUploadResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'GetVodPlaybackResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawGetVodPlaybackResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ListVodVideosResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawListVodVideosResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'RecordVodWatchHistoryResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawRecordVodWatchHistoryResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ListVodWatchHistoryResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawListVodWatchHistoryResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'DeleteVodWatchHistoryResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawDeleteVodWatchHistoryResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ClearVodWatchHistoryResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawClearVodWatchHistoryResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'CreateLiveRoomResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawCreateLiveRoomResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'EnterLiveRoomResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawEnterLiveRoomResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'StartLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawStartLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'StopLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawStopLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ApplyLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawApplyLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ListLinkMicApplicationsResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawListLinkMicApplicationsResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'ApproveLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawApproveLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'RejectLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawRejectLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'JoinLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawJoinLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'LeaveLinkMicResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawLeaveLinkMicResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'LiveABRProfile', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawLiveAbrProfile', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'EnsureLiveABRResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawEnsureLiveAbrResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'StudioOriginStream', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawStudioOriginStream', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'GetStudioSnapshotResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawGetStudioSnapshotResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'GetStudioQualityResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawGetStudioQualityResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'StopStudioPublishResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawStopStudioPublishResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'StartPkBattleResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawStartPkBattleResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'AcceptPkBattleResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawAcceptPkBattleResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'EndPkBattleResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawEndPkBattleResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'GetActivePkSessionResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawGetActivePkSessionResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'SendDanmakuResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawSendDanmakuResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'SendGiftResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawSendGiftResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'SendLikeResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawSendLikeResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'GetWalletBalanceResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawGetWalletBalanceResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'RechargeWalletResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawRechargeWalletResponse', wireCase: 'camel' },
  { proto: 'api/bff/web/v1/bff.proto', message: 'GetRoomContributionsResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawGetRoomContributionsResponse', wireCase: 'camel' },

  // Shared domain wire messages -> types.ts
  { proto: 'api/vod/v1/vod.proto', message: 'VideoAsset', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawVideoAsset', wireCase: 'camel' },
  { proto: 'api/vod/v1/vod.proto', message: 'WatchHistoryItem', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawWatchHistoryItem', wireCase: 'camel' },
  { proto: 'api/vod/v1/vod.proto', message: 'UploadedPart', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawUploadedPart', wireCase: 'camel' },
  { proto: 'api/vod/v1/vod.proto', message: 'SignedUploadPart', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawSignedUploadPart', wireCase: 'camel' },
  { proto: 'api/live/v1/live.proto', message: 'LiveRoom', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawLiveRoom', wireCase: 'camel' },
  { proto: 'api/live/v1/live.proto', message: 'LinkMicApplication', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawLinkMicApplication', wireCase: 'camel' },
  { proto: 'api/live/v1/live.proto', message: 'PkSession', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawPkSession', wireCase: 'camel' },
  { proto: 'api/gslb/v1/gslb.proto', message: 'SignedStreamLine', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawSignedStreamLine', wireCase: 'camel' },
  { proto: 'api/drm/v1/drm.proto', message: 'IssuePlayTokenResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawPlayToken', wireCase: 'camel' },
  { proto: 'api/drm/v1/drm.proto', message: 'WatermarkConfig', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawDrmWatermark', wireCase: 'camel' },
  { proto: 'api/interact/v1/interact.proto', message: 'IssueWsTokenResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawWsToken', wireCase: 'camel' },
  { proto: 'api/interact/v1/interact.proto', message: 'RoomContribution', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawRoomContribution', wireCase: 'camel' },
  { proto: 'api/common/v1/common.proto', message: 'MediaProfile', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawMediaProfile', wireCase: 'camel' },

  // QoE telemetry wire contract -> api.ts / types.ts
  { proto: 'api/qoe/v1/qoe.proto', message: 'QoeEvent', tsFile: 'web/apps/portal/src/lib/api.ts', tsInterface: 'QoeReportEvent', wireCase: 'snake' },
  { proto: 'api/qoe/v1/qoe.proto', message: 'ReportQoeBatchResponse', tsFile: 'web/apps/portal/src/lib/types.ts', tsInterface: 'RawQoeReportResponse', wireCase: 'camel' },
  { proto: 'api/qoe/v1/qoe.proto', message: 'RoomQualityResponse', tsFile: 'web/apps/portal/src/lib/api.ts', tsInterface: 'RoomQuality', wireCase: 'camel' },
];

/**
 * Validate all mapped contracts under repoRoot (or overridden file contents).
 * Returns `{ checkedMessages, checkedFields, errors }`.
 */
export function validateContracts({ repoRoot = DEFAULT_REPO_ROOT, mappings = CONTRACT_MAPPINGS, fileOverrides = new Map() } = {}) {
  const protoCache = new Map();
  const tsCache = new Map();

  const readText = (relPath) => {
    if (fileOverrides.has(relPath)) return fileOverrides.get(relPath);
    return fs.readFileSync(path.join(repoRoot, relPath), 'utf8');
  };

  const getProto = (relPath) => {
    if (!protoCache.has(relPath)) {
      protoCache.set(relPath, parseProtoMessages(readText(relPath)));
    }
    return protoCache.get(relPath);
  };

  const getTs = (relPath) => {
    if (!tsCache.has(relPath)) {
      tsCache.set(relPath, parseTsInterfaces(readText(relPath)));
    }
    return tsCache.get(relPath);
  };

  const errors = [];
  let checkedFields = 0;

  for (const mapping of mappings) {
    const protoMsgs = getProto(mapping.proto);
    const fields = protoMsgs.get(mapping.message);
    if (!fields) {
      errors.push(`Missing proto message ${mapping.proto}:${mapping.message}`);
      continue;
    }
    const tsInterfaces = getTs(mapping.tsFile);
    const tsProps = tsInterfaces.get(mapping.tsInterface);
    if (!tsProps) {
      errors.push(`Missing TS interface ${mapping.tsFile}:${mapping.tsInterface} (mapped from ${mapping.proto}:${mapping.message})`);
      continue;
    }

    for (const protoField of fields) {
      checkedFields++;
      const expectedProp = mapping.wireCase === 'snake' ? protoField : snakeToCamel(protoField);
      if (!tsProps.has(expectedProp)) {
        errors.push(
          `Contract drift: ${mapping.proto}:${mapping.message}.${protoField} expects '${expectedProp}' in ${mapping.tsFile}:${mapping.tsInterface}`,
        );
      }
    }
  }

  return {
    checkedMessages: mappings.length,
    checkedFields,
    errors,
  };
}

if (process.argv[1] && path.resolve(process.argv[1]) === __filename) {
  const result = validateContracts();
  if (result.errors.length > 0) {
    console.error(`Proto <-> TS contract check FAILED (${result.errors.length} issue(s)):`);
    for (const err of result.errors) {
      console.error(`  - ${err}`);
    }
    process.exit(1);
  }
  console.log(
    `Proto <-> TS contract check PASSED (${result.checkedMessages} messages, ${result.checkedFields} fields verified).`,
  );
}
