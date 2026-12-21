import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildLiveQualityOptions,
  buildQualityOptionsFromHlsLevels,
  buildQualityOptionsFromProfiles,
  buildVodQualityOptions,
  formatActiveQualityStatus,
  formatBitrateFromBps,
  formatBitrateMbpsFromKbps,
  formatCodecLabel,
  formatResolution,
  isAutoQualityId,
  normalizeDisplayHeight,
  pickDefaultQualityId,
  qualityLabelForHeight,
  resolveHlsLevelIndex,
  resolveInitialLiveProtocol,
  resolveLivePlaybackTarget,
  resolveProfileForQuality,
  resolveVariantPlaylistUrl,
} from '../lib/qualityControl.ts';
import type {
  HlsLevelInfo,
  MediaProfileLike,
  QualityOption,
} from '../lib/qualityControl.ts';

const HLS_LEVELS: HlsLevelInfo[] = [
  {
    levelIndex: 2,
    height: 480,
    width: 854,
    bitrate: 1_000_000,
    videoCodec: 'avc1.4d401f',
    name: '',
  },
  {
    levelIndex: 0,
    height: 1080,
    width: 1920,
    bitrate: 5_000_000,
    videoCodec: 'avc1.640028',
    name: '',
  },
  {
    levelIndex: 1,
    height: 720,
    width: 1280,
    bitrate: 2_500_000,
    videoCodec: 'avc1.64001f',
    name: '',
  },
];

const PROFILES: MediaProfileLike[] = [
  {
    quality: '720p',
    width: 1280,
    height: 720,
    bitrateKbps: 2500,
    codec: 'h264',
    playlistPath: '/vod-media/vid_1/720p.m3u8',
  },
  {
    quality: '1080p',
    width: 1920,
    height: 1080,
    bitrateKbps: 5000,
    codec: 'h264',
    playlistPath: '/vod-media/vid_1/1080p.m3u8',
  },
  {
    quality: '480p',
    width: 854,
    height: 480,
    bitrateKbps: 1000,
    codec: 'h264',
    playlistPath: '',
  },
];

const OFFLINE_FALLBACK: QualityOption[] = [
  { id: 'uhd-hevc', label: '4K H.265', detail: '3840×2160 · HDR10 · HEVC 硬解' },
  { id: '1080p', label: '1080P', detail: '1920×1080 · H.264 · 6 Mbps' },
];

test('quality labels format real resolution, codec and bitrate values', () => {
  assert.equal(qualityLabelForHeight(1080), '1080P');
  assert.equal(qualityLabelForHeight(720), '720P');
  assert.equal(qualityLabelForHeight(480), '480P');
  assert.equal(qualityLabelForHeight(2160), '4K');
  assert.equal(qualityLabelForHeight(0), '');
  assert.equal(formatResolution(1920, 1080), '1920×1080');
  assert.equal(formatResolution(0, 720), '720p');
  assert.equal(formatBitrateMbpsFromKbps(2500), '2.5 Mbps');
  assert.equal(formatBitrateMbpsFromKbps(12000), '12 Mbps');
  assert.equal(formatBitrateFromBps(2_500_000), '2.5 Mbps');
  assert.equal(formatBitrateFromBps(0), '');
  assert.equal(formatCodecLabel('avc1.640028'), 'H.264');
  assert.equal(formatCodecLabel('hvc1.1.6.L93.B0'), 'H.265');
  assert.equal(formatCodecLabel('h265'), 'H.265');
});

test('normalizeDisplayHeight maps CUDA 1088 macroblock height to 1080', () => {
  assert.equal(normalizeDisplayHeight(1088), 1080);
  assert.equal(normalizeDisplayHeight(1080), 1080);
  assert.equal(normalizeDisplayHeight(720), 720);
  assert.equal(normalizeDisplayHeight(720.4), 720);
  assert.equal(normalizeDisplayHeight(720.6), 721);
  assert.equal(normalizeDisplayHeight(0), 0);
  assert.equal(normalizeDisplayHeight(-5), 0);
  assert.equal(normalizeDisplayHeight(Number.NaN), 0);
  assert.equal(normalizeDisplayHeight(Number.POSITIVE_INFINITY), 0);
  assert.equal(qualityLabelForHeight(1088), '1080P');
  assert.equal(formatResolution(1920, 1088), '1920×1080');
  assert.equal(formatResolution(0, 1088), '1080p');
});

test('1088 macroblock-aligned HLS levels display and resolve as 1080p', () => {
  const levels: HlsLevelInfo[] = [
    {
      levelIndex: 0,
      trackId: 11,
      height: 1088,
      width: 1920,
      bitrate: 5_000_000,
      videoCodec: 'avc1.640028',
      name: '1080p',
    },
    {
      levelIndex: 1,
      trackId: 12,
      height: 1088,
      width: 1920,
      bitrate: 3_500_000,
      videoCodec: 'hvc1.1.6.L120.90',
      name: '1080p_hevc',
    },
    {
      levelIndex: 2,
      trackId: 13,
      height: 720,
      width: 1280,
      bitrate: 2_500_000,
      videoCodec: 'avc1.64001f',
      name: '720p',
    },
  ];
  const options = buildQualityOptionsFromHlsLevels(levels);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '1080p_hevc', '720p'],
  );
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[1]?.detail, '1920×1080 · H.264 · 5 Mbps');
  assert.equal(options[2]?.label, '1080P HEVC');
  assert.equal(options[2]?.detail, '1920×1080 · H.265 · 3.5 Mbps');
  assert.equal(resolveHlsLevelIndex(levels, '1080p'), 0);
  assert.equal(resolveHlsLevelIndex(levels, '1080p_hevc'), 1);
  assert.equal(resolveHlsLevelIndex(levels, '1920x1080'), 0);
  assert.equal(resolveHlsLevelIndex(levels, '1088p'), 0);
  assert.equal(levels[resolveHlsLevelIndex(levels, '1080p_hevc')]?.trackId, 12);
});

test('1088 macroblock-aligned profiles display and resolve as 1080p', () => {
  const profiles: MediaProfileLike[] = [
    {
      quality: '1080p_hevc',
      width: 1920,
      height: 1088,
      bitrateKbps: 3500,
      codec: 'h265',
    },
    {
      quality: '1080p',
      width: 1920,
      height: 1088,
      bitrateKbps: 5000,
      codec: 'h264',
    },
    {
      quality: '720p',
      width: 1280,
      height: 720,
      bitrateKbps: 2500,
      codec: 'h264',
    },
  ];
  const options = buildQualityOptionsFromProfiles(profiles);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '1080p_hevc', '720p'],
  );
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[1]?.detail, '1920×1080 · H.264 · 5 Mbps');
  assert.equal(options[2]?.label, '1080P HEVC');
  assert.equal(options[2]?.detail, '1920×1080 · H.265 · 3.5 Mbps');
  assert.equal(resolveProfileForQuality(profiles, '1080p')?.codec, 'h264');
  assert.equal(resolveProfileForQuality(profiles, '1080p_hevc')?.codec, 'h265');
  assert.equal(resolveProfileForQuality(profiles, '1920x1080')?.codec, 'h264');
});

test('formatActiveQualityStatus normalizes 1088 active heights to 1080P', () => {
  const options = buildQualityOptionsFromHlsLevels([
    { levelIndex: 0, height: 1088, width: 1920, bitrate: 5_000_000, videoCodec: 'avc1' },
    { levelIndex: 1, height: 720, width: 1280, bitrate: 2_500_000, videoCodec: 'avc1' },
  ]);
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: 'auto',
      activeLevel: { auto: true, levelIndex: 0, height: 1088, bitrate: 5_000_000 },
      options,
    }),
    '自适应 ABR · 1080P',
  );
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: '1080p',
      activeLevel: { auto: false, levelIndex: 0, height: 1088, bitrate: 5_000_000 },
      options,
    }),
    '1080P · 5 Mbps',
  );
  const profiles: MediaProfileLike[] = [
    { quality: '1080p', width: 1920, height: 1088, bitrateKbps: 5000, codec: 'h264' },
  ];
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: '1080p',
      activeLevel: null,
      profiles,
    }),
    '1080P · 5 Mbps',
  );
});

test('buildQualityOptionsFromHlsLevels prepends auto ABR and sorts real rungs high-to-low', () => {
  const options = buildQualityOptionsFromHlsLevels(HLS_LEVELS);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '720p', '480p'],
  );
  assert.equal(options[0]?.label, '自动 ABR');
  assert.match(options[0]?.detail ?? '', /3 档自适应/);
  assert.match(options[0]?.detail ?? '', /1 Mbps–5 Mbps/);
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[1]?.detail, '1920×1080 · H.264 · 5 Mbps');
  assert.equal(options[2]?.label, '720P');
  assert.equal(options[2]?.detail, '1280×720 · H.264 · 2.5 Mbps');
  assert.equal(options[3]?.label, '480P');
  assert.equal(options[3]?.detail, '854×480 · H.264 · 1 Mbps');
});

test('buildQualityOptionsFromHlsLevels uses a single real rung without auto for single-variant streams', () => {
  const options = buildQualityOptionsFromHlsLevels([
    {
      levelIndex: 0,
      height: 1080,
      width: 1920,
      bitrate: 3_500_000,
      videoCodec: 'avc1.640028',
    },
  ]);
  assert.equal(options.length, 1);
  assert.equal(options[0]?.id, '1080p');
  assert.equal(options[0]?.label, '1080P');
  assert.equal(options[0]?.detail, '1920×1080 · H.264 · 3.5 Mbps');
  assert.deepEqual(buildQualityOptionsFromHlsLevels([]), []);
  assert.deepEqual(buildQualityOptionsFromHlsLevels(null), []);
});

test('buildQualityOptionsFromProfiles builds rungs from PostgreSQL MediaProfiles', () => {
  const options = buildQualityOptionsFromProfiles(PROFILES);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '720p', '480p'],
  );
  assert.equal(options[0]?.label, '自动 ABR');
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[1]?.detail, '1920×1080 · H.264 · 5 Mbps');
  assert.equal(options[2]?.label, '720P');
  assert.equal(options[2]?.detail, '1280×720 · H.264 · 2.5 Mbps');

  const single = buildQualityOptionsFromProfiles([PROFILES[1]!]);
  assert.equal(single.length, 1);
  assert.equal(single[0]?.id, '1080p');
  assert.equal(single[0]?.label, '1080P');
  assert.deepEqual(buildQualityOptionsFromProfiles([]), []);
});

test('buildVodQualityOptions prioritizes hls levels, then profiles, with offline fallback only for demo', () => {
  const fromHls = buildVodQualityOptions({
    hlsLevels: HLS_LEVELS,
    profiles: PROFILES,
  });
  assert.equal(fromHls[0]?.id, 'auto');
  assert.equal(fromHls[1]?.id, '1080p');

  const fromProfiles = buildVodQualityOptions({
    hlsLevels: [],
    profiles: PROFILES,
  });
  assert.equal(fromProfiles[0]?.id, 'auto');
  assert.equal(fromProfiles[1]?.id, '1080p');

  const offline = buildVodQualityOptions({
    hlsLevels: HLS_LEVELS,
    profiles: PROFILES,
    offlineDemo: true,
    offlineFallback: OFFLINE_FALLBACK,
  });
  assert.deepEqual(offline, OFFLINE_FALLBACK);

  const pending = buildVodQualityOptions({
    hlsLevels: [],
    profiles: [],
    offlineDemo: false,
    offlineFallback: OFFLINE_FALLBACK,
  });
  assert.equal(pending.length, 1);
  assert.equal(pending[0]?.id, 'auto');
  assert.notEqual(pending[0]?.id, 'uhd-hevc');
});

test('pickDefaultQualityId chooses auto for multi-variant and highest rung otherwise', () => {
  const multi = buildQualityOptionsFromHlsLevels(HLS_LEVELS);
  assert.equal(pickDefaultQualityId(multi, 'auto'), 'auto');
  const single = buildQualityOptionsFromProfiles([PROFILES[1]!]);
  assert.equal(pickDefaultQualityId(single, 'auto'), '1080p');
  assert.equal(pickDefaultQualityId([], 'fallback'), 'fallback');
});

test('resolveHlsLevelIndex matches height, level index, dimension, name and auto ids', () => {
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, 'auto'), -1);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, 'abr'), -1);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '1080p'), 0);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '720P'), 1);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '480p'), 2);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, 'level-2'), 2);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, 'hls-level-1'), 1);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '1280x720'), 1);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '1920x1080'), 0);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '1080'), 0);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, '2'), 2);
  assert.equal(resolveHlsLevelIndex(HLS_LEVELS, 'unknown'), -1);
  assert.equal(resolveHlsLevelIndex([], '720p'), -1);

  const named: HlsLevelInfo[] = [
    { levelIndex: 0, height: 0, width: 0, bitrate: 800_000, name: 'audio-low' },
    { levelIndex: 1, height: 2160, width: 3840, bitrate: 15_000_000, name: 'uhd' },
  ];
  assert.equal(resolveHlsLevelIndex(named, '4k'), 1);
  assert.equal(resolveHlsLevelIndex(named, 'audio-low'), 0);

  const duplicateHeights: HlsLevelInfo[] = [
    { levelIndex: 0, height: 1080, width: 1920, bitrate: 6_000_000, videoCodec: 'hvc1' },
    { levelIndex: 1, height: 1080, width: 1920, bitrate: 4_000_000, videoCodec: 'avc1' },
  ];
  assert.equal(resolveHlsLevelIndex(duplicateHeights, '1080p'), 0);
  assert.equal(resolveHlsLevelIndex(duplicateHeights, '1080p-l1'), 1);
});

test('resolveProfileForQuality matches profiles by id, height and quality label', () => {
  assert.equal(resolveProfileForQuality(PROFILES, 'auto'), null);
  assert.equal(resolveProfileForQuality(PROFILES, '1080p')?.quality, '1080p');
  assert.equal(resolveProfileForQuality(PROFILES, '720P')?.height, 720);
  assert.equal(resolveProfileForQuality(PROFILES, '4k'), null);
  assert.equal(resolveProfileForQuality(PROFILES, '1920x1080')?.quality, '1080p');

  const with4k: MediaProfileLike[] = [
    ...PROFILES,
    {
      quality: '4K',
      width: 3840,
      height: 2160,
      bitrateKbps: 15000,
      codec: 'h265',
      playlistPath: '/vod-media/vid_1/4k.m3u8',
    },
  ];
  assert.equal(resolveProfileForQuality(with4k, '4k')?.height, 2160);
  assert.equal(resolveProfileForQuality(with4k, '2160p')?.quality, '4K');
});

test('resolveVariantPlaylistUrl only returns a distinct direct variant playlist', () => {
  const master = '/minio-vod/vod-media/vid_1/master.m3u8';
  assert.equal(
    resolveVariantPlaylistUrl(master, PROFILES[1]),
    '/minio-vod/vod-media/vid_1/1080p.m3u8',
  );
  assert.equal(resolveVariantPlaylistUrl(master, { ...PROFILES[1]!, playlistPath: '' }), '');
  assert.equal(
    resolveVariantPlaylistUrl(master, {
      ...PROFILES[1]!,
      playlistPath: '/vod-media/vid_1/master.m3u8',
    }),
    '',
  );
  assert.equal(resolveVariantPlaylistUrl('', PROFILES[1]), '');
  assert.equal(resolveVariantPlaylistUrl(master, null), '');
});

test('formatActiveQualityStatus reflects real active hls level or profile metadata', () => {
  const options = buildQualityOptionsFromHlsLevels(HLS_LEVELS);
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: 'auto',
      activeLevel: {
        auto: true,
        levelIndex: 1,
        height: 720,
        bitrate: 2_500_000,
      },
      options,
    }),
    '自适应 ABR · 720P',
  );
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: '1080p',
      activeLevel: {
        auto: false,
        levelIndex: 0,
        height: 1080,
        bitrate: 5_000_000,
      },
      options,
    }),
    '1080P · 5 Mbps',
  );
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: '720p',
      activeLevel: null,
      options: buildQualityOptionsFromProfiles(PROFILES),
      profiles: PROFILES,
    }),
    '720P · 2.5 Mbps',
  );
  assert.equal(
    formatActiveQualityStatus({
      activeQualityId: 'auto',
      activeLevel: null,
      options,
    }),
    '自适应 ABR',
  );
  assert.equal(isAutoQualityId('auto'), true);
  assert.equal(isAutoQualityId('自动 ABR'), true);
  assert.equal(isAutoQualityId('720p'), false);
});

test('buildLiveQualityOptions surfaces real SRS origin metadata honestly', () => {
  const detected = buildLiveQualityOptions({
    width: 1920,
    height: 1080,
    bitrateKbps: 2833,
    videoCodec: 'H264',
  });
  assert.equal(detected.length, 1);
  assert.equal(detected[0]?.id, 'origin');
  assert.equal(detected[0]?.label, '原画 1080P');
  assert.equal(
    detected[0]?.detail,
    '1920×1080 · 2833 kbps · H264 · SRS 源流',
  );

  const push720 = buildLiveQualityOptions({
    width: 1280,
    height: 720,
    bitrateKbps: 1500,
    videoCodec: 'H264',
  });
  assert.equal(push720[0]?.label, '原画 720P');
  assert.match(push720[0]?.detail ?? '', /1280×720 · 1500 kbps/);

  const unknown = buildLiveQualityOptions(null);
  assert.equal(unknown.length, 1);
  assert.equal(unknown[0]?.id, 'origin');
  assert.equal(unknown[0]?.label, '原画');
  assert.equal(unknown[0]?.detail, 'SRS 源流');
});

test('multi-codec HLS levels keep distinct ids, labels and precise resolvers', () => {
  const levels: HlsLevelInfo[] = [
    {
      levelIndex: 0,
      height: 1080,
      width: 1920,
      bitrate: 5_000_000,
      videoCodec: 'avc1.640028',
      name: '1080p',
    },
    {
      levelIndex: 1,
      height: 1080,
      width: 1920,
      bitrate: 3_500_000,
      videoCodec: 'hvc1.1.6.L120.90',
      name: '1080p_hevc',
    },
    {
      levelIndex: 2,
      height: 720,
      width: 1280,
      bitrate: 2_500_000,
      videoCodec: 'avc1.64001f',
      name: '720p',
    },
    {
      levelIndex: 3,
      height: 480,
      width: 854,
      bitrate: 1_000_000,
      videoCodec: 'avc1.4d401e',
      name: '480p',
    },
  ];
  const options = buildQualityOptionsFromHlsLevels(levels);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '1080p_hevc', '720p', '480p'],
  );
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[2]?.label, '1080P HEVC');
  assert.equal(options[2]?.detail, '1920×1080 · H.265 · 3.5 Mbps');
  assert.equal(resolveHlsLevelIndex(levels, '1080p'), 0);
  assert.equal(resolveHlsLevelIndex(levels, '1080p_hevc'), 1);
  assert.equal(resolveHlsLevelIndex(levels, '1080P_HEVC'), 1);
  assert.equal(resolveHlsLevelIndex(levels, '720p'), 2);
});

test('multi-codec profiles keep 1080p and 1080p_hevc selectable without conflict', () => {
  const profiles: MediaProfileLike[] = [
    {
      quality: '720p',
      width: 1280,
      height: 720,
      bitrateKbps: 2500,
      codec: 'h264',
    },
    {
      quality: '480p',
      width: 854,
      height: 480,
      bitrateKbps: 1000,
      codec: 'h264',
    },
    {
      quality: '1080p',
      width: 1920,
      height: 1080,
      bitrateKbps: 5000,
      codec: 'h264',
    },
    {
      quality: '1080p_hevc',
      width: 1920,
      height: 1080,
      bitrateKbps: 3500,
      codec: 'h265',
    },
    {
      quality: '1080p_av1',
      width: 1920,
      height: 1080,
      bitrateKbps: 2500,
      codec: 'av1',
    },
  ];
  const options = buildQualityOptionsFromProfiles(profiles);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '1080p_hevc', '1080p_av1', '720p', '480p'],
  );
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[2]?.label, '1080P HEVC');
  assert.equal(options[3]?.label, '1080P AV1');
  assert.equal(resolveProfileForQuality(profiles, '1080p')?.codec, 'h264');
  assert.equal(resolveProfileForQuality(profiles, '1080p_hevc')?.codec, 'h265');
  assert.equal(resolveProfileForQuality(profiles, '1080P_HEVC')?.quality, '1080p_hevc');
  assert.equal(resolveProfileForQuality(profiles, '1080p_av1')?.codec, 'av1');
});

test('buildLiveQualityOptions keeps legacy single-arg behavior and adds auto/rungs for multi-quality ABR', () => {
  const meta = {
    width: 1920,
    height: 1080,
    bitrateKbps: 4500,
    videoCodec: 'H264',
  };
  const legacy = buildLiveQualityOptions(meta);
  assert.deepEqual(legacy, [
    {
      id: 'origin',
      label: '原画 1080P',
      detail: '1920×1080 · 4500 kbps · H264 · SRS 源流',
    },
  ]);
  // Empty/insufficient ABR input stays honest with only origin.
  assert.deepEqual(buildLiveQualityOptions(meta, {}), legacy);
  assert.deepEqual(
    buildLiveQualityOptions(meta, {
      profiles: [
        { quality: 'origin', width: 1920, height: 1080, bitrateKbps: 4500, codec: 'h264' },
      ],
    }),
    legacy,
  );
  assert.deepEqual(
    buildLiveQualityOptions(meta, {
      hlsLevels: [HLS_LEVELS[0]!],
      derivedStreams: [],
      profiles: [],
    }),
    legacy,
  );

  const fromProfiles = buildLiveQualityOptions(meta, {
    profiles: [
      { quality: 'origin', width: 1920, height: 1080, bitrateKbps: 4500, codec: 'h264' },
      { quality: '360p', width: 640, height: 360, bitrateKbps: 600, codec: 'h264' },
      { quality: '720p', width: 1280, height: 720, bitrateKbps: 2500, codec: 'h264' },
      { quality: '480p', width: 854, height: 480, bitrateKbps: 1000, codec: 'h264' },
    ],
    hasAbrMaster: true,
  });
  assert.deepEqual(
    fromProfiles.map((option) => option.id),
    ['auto', 'origin', '720p', '480p', '360p'],
  );
  assert.equal(fromProfiles[0]?.label, '自动 ABR');
  assert.match(fromProfiles[0]?.detail ?? '', /HLS 自动 ABR/);
  assert.equal(fromProfiles[1]?.label, '原画 1080P');
  assert.equal(fromProfiles[2]?.label, '720P');
  assert.equal(fromProfiles[2]?.detail, '1280×720 · 2.5 Mbps · H.264');
  assert.equal(fromProfiles[3]?.detail, '854×480 · 1 Mbps · H.264');
  assert.equal(fromProfiles[4]?.detail, '640×360 · 0.6 Mbps · H.264');

  const fromDerived = buildLiveQualityOptions(meta, {
    derivedStreams: [
      {
        quality: '480p',
        stream: { width: 854, height: 480, bitrateKbps: 1000, videoCodec: 'H264' },
      },
      {
        quality: '720p',
        stream: { width: 1280, height: 720, bitrateKbps: 2500, videoCodec: 'H264' },
      },
    ],
  });
  assert.deepEqual(
    fromDerived.map((option) => option.id),
    ['auto', 'origin', '720p', '480p'],
  );
  assert.equal(fromDerived[2]?.detail, '1280×720 · 2.5 Mbps · H.264');

  const fromHls = buildLiveQualityOptions(meta, {
    hlsLevels: [
      { levelIndex: 0, height: 1080, width: 1920, bitrate: 4_500_000, videoCodec: 'avc1' },
      { levelIndex: 1, height: 720, width: 1280, bitrate: 2_500_000, videoCodec: 'avc1' },
      { levelIndex: 2, height: 480, width: 854, bitrate: 1_000_000, videoCodec: 'avc1' },
    ],
    hasAbrMaster: true,
  });
  assert.deepEqual(
    fromHls.map((option) => option.id),
    ['auto', 'origin', '720p', '480p'],
  );
  assert.match(fromHls[0]?.detail ?? '', /HLS 自动 ABR/);
});

test('resolveLivePlaybackTarget covers auto, manual rungs and origin protocol matrix', () => {
  const master = '/api/v1/live/rooms/room_abc/master.m3u8';
  const baseFlv = '/srs-live/live/room_abc.flv';
  const baseHls = '/srs-live/live/room_abc.m3u8';
  const baseInput = {
    abrMasterHlsUrl: master,
    baseFlvUrl: baseFlv,
    baseHlsUrl: baseHls,
    app: 'live',
    streamName: 'room_abc',
    activeDerivedQualities: ['480p'],
  };

  // auto: HLS master when ABR master is usable.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: 'auto',
      liveProtocol: 'flv',
      hasMultiQuality: true,
    }),
    { url: master, streamType: 'hls', effectiveProtocol: 'hls' },
  );
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: 'auto',
      liveProtocol: 'hls',
      hasMultiQuality: true,
    }),
    { url: master, streamType: 'hls', effectiveProtocol: 'hls' },
  );
  // auto without usable master degrades to origin on the current protocol.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      abrMasterHlsUrl: '',
      qualityId: 'auto',
      liveProtocol: 'flv',
    }),
    { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' },
  );
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      abrMasterHlsUrl: '',
      qualityId: 'auto',
      liveProtocol: 'hls',
    }),
    { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' },
  );
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: 'auto',
      liveProtocol: 'flv',
      hasMultiQuality: false,
    }),
    { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' },
  );

  // manual rung on HLS keeps the master playlist for seamless hls.js switching.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: '720p',
      liveProtocol: 'hls',
      hasMultiQuality: true,
    }),
    { url: master, streamType: 'hls', effectiveProtocol: 'hls' },
  );
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      abrMasterHlsUrl: '',
      qualityId: '720p',
      liveProtocol: 'hls',
    }),
    { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' },
  );

  // manual rung on FLV: active derivative -> FLV sub-stream.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: '480p',
      liveProtocol: 'flv',
      hasMultiQuality: true,
    }),
    {
      url: '/srs-live/live/room_abc_480p.flv',
      streamType: 'flv',
      effectiveProtocol: 'flv',
    },
  );
  // manual rung on FLV not yet active -> switch to HLS master when available.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: '720p',
      liveProtocol: 'flv',
      hasMultiQuality: true,
    }),
    { url: master, streamType: 'hls', effectiveProtocol: 'hls' },
  );
  // manual rung on FLV not active and no master -> fall back to origin FLV.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      abrMasterHlsUrl: '',
      qualityId: '720p',
      liveProtocol: 'flv',
    }),
    { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' },
  );

  // origin follows current protocol.
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: 'origin',
      liveProtocol: 'flv',
      hasMultiQuality: true,
    }),
    { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' },
  );
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      qualityId: 'origin',
      liveProtocol: 'hls',
      hasMultiQuality: true,
    }),
    { url: master, streamType: 'hls', effectiveProtocol: 'hls' },
  );
  assert.deepEqual(
    resolveLivePlaybackTarget({
      ...baseInput,
      abrMasterHlsUrl: '',
      qualityId: 'origin',
      liveProtocol: 'hls',
    }),
    { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' },
  );
});

test('resolveInitialLiveProtocol defaults to FLV whenever MSE/FLV and an FLV line exist', () => {
  assert.equal(
    resolveInitialLiveProtocol({
      flvSupported: true,
      hasFlvUrl: true,
      hasHlsUrl: true,
    }),
    'flv',
  );
  assert.equal(
    resolveInitialLiveProtocol({
      flvSupported: true,
      hasFlvUrl: true,
      hasHlsUrl: false,
    }),
    'flv',
  );
});

test('resolveInitialLiveProtocol falls back to LL-HLS only when FLV is unsupported or unavailable', () => {
  assert.equal(
    resolveInitialLiveProtocol({
      flvSupported: false,
      hasFlvUrl: true,
      hasHlsUrl: true,
    }),
    'hls',
  );
  assert.equal(
    resolveInitialLiveProtocol({
      flvSupported: true,
      hasFlvUrl: false,
      hasHlsUrl: true,
    }),
    'hls',
  );
  assert.equal(
    resolveInitialLiveProtocol({
      flvSupported: false,
      hasFlvUrl: false,
      hasHlsUrl: false,
    }),
    'hls',
  );
});
