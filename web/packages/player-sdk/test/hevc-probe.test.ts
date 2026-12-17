import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  DEFAULT_HEVC_PROBE_PROFILE,
  HEVC_CODEC,
  probeHevcHardwareSupport,
  selectPreferredCodec,
} from '../src/index.ts';
import type {
  HevcDecodingConfiguration,
  HevcProbeResult,
  MediaCapabilitiesDecodingInfo,
  MediaCapabilitiesLike,
} from '../src/index.ts';

function makeCapabilities(
  response: MediaCapabilitiesDecodingInfo | (() => Promise<MediaCapabilitiesDecodingInfo>),
): {
  capabilities: MediaCapabilitiesLike;
  calls: HevcDecodingConfiguration[];
} {
  const calls: HevcDecodingConfiguration[] = [];
  const capabilities: MediaCapabilitiesLike = {
    async decodingInfo(configuration: HevcDecodingConfiguration) {
      calls.push(configuration);
      if (typeof response === 'function') {
        return response();
      }
      return response;
    },
  };
  return { capabilities, calls };
}

describe('probeHevcHardwareSupport', () => {
  it('accepts HEVC when supported===true and powerEfficient===true (hardware decode)', async () => {
    const { capabilities, calls } = makeCapabilities({
      supported: true,
      smooth: true,
      powerEfficient: true,
    });
    const result = await probeHevcHardwareSupport({
      mediaCapabilities: capabilities,
    });

    assert.equal(result.hevcSupported, true);
    assert.equal(result.supported, true);
    assert.equal(result.powerEfficient, true);
    assert.equal(result.codec, HEVC_CODEC);
    assert.match(result.reason, /hardware/i);
    assert.equal(calls.length, 1);
    assert.deepEqual(calls[0], {
      type: 'media-source',
      video: {
        contentType: HEVC_CODEC,
        width: DEFAULT_HEVC_PROBE_PROFILE.width,
        height: DEFAULT_HEVC_PROBE_PROFILE.height,
        bitrate: DEFAULT_HEVC_PROBE_PROFILE.bitrate,
        framerate: DEFAULT_HEVC_PROBE_PROFILE.framerate,
      },
    });
    assert.equal(calls[0]?.video.contentType, 'video/mp4; codecs="hvc1.1.6.L120.90"');
    assert.equal(selectPreferredCodec(result, true), 'h265');
    assert.equal(selectPreferredCodec(result, false), 'h264');
  });

  it('forwards optional resolution/framerate/bitrate overrides (4K@60fps)', async () => {
    const { capabilities, calls } = makeCapabilities({
      supported: true,
      powerEfficient: true,
    });
    const result = await probeHevcHardwareSupport({
      mediaCapabilities: capabilities,
      width: 3840,
      height: 2160,
      framerate: 60,
      bitrate: 15_000_000,
    });

    assert.equal(result.hevcSupported, true);
    assert.deepEqual(calls[0]?.video, {
      contentType: HEVC_CODEC,
      width: 3840,
      height: 2160,
      bitrate: 15_000_000,
      framerate: 60,
    });
    assert.deepEqual(result.configuration.video, calls[0]?.video);
  });

  it('rejects software-only decoding (supported===true, powerEfficient===false)', async () => {
    const { capabilities } = makeCapabilities({
      supported: true,
      smooth: true,
      powerEfficient: false,
    });
    const result = await probeHevcHardwareSupport({
      mediaCapabilities: capabilities,
    });

    assert.equal(result.supported, true);
    assert.equal(result.powerEfficient, false);
    assert.equal(result.hevcSupported, false);
    assert.match(result.reason, /software/i);
    assert.match(result.reason, /powerEfficient=false/);
    assert.equal(selectPreferredCodec(result, true), 'h264');
  });

  it('rejects unsupported codec even if powerEfficient is reported true', async () => {
    const { capabilities } = makeCapabilities({
      supported: false,
      powerEfficient: true,
    });
    const result = await probeHevcHardwareSupport({
      mediaCapabilities: capabilities,
    });

    assert.equal(result.supported, false);
    assert.equal(result.hevcSupported, false);
    assert.match(result.reason, /not supported/i);
    assert.equal(selectPreferredCodec(result, true), 'h264');
  });

  it('degrades safely when MediaCapabilities API is missing', async () => {
    const explicitNull = await probeHevcHardwareSupport({
      mediaCapabilities: null,
    });
    assert.equal(explicitNull.hevcSupported, false);
    assert.equal(explicitNull.supported, false);
    assert.equal(explicitNull.powerEfficient, false);
    assert.match(explicitNull.reason, /MediaCapabilities/);
    assert.equal(selectPreferredCodec(explicitNull, true), 'h264');

    const missingMethod = await probeHevcHardwareSupport({
      mediaCapabilities: {} as unknown as MediaCapabilitiesLike,
    });
    assert.equal(missingMethod.hevcSupported, false);
    assert.match(missingMethod.reason, /MediaCapabilities/);
  });

  it('uses navigator.mediaCapabilities when no implementation is injected', async () => {
    const { capabilities, calls } = makeCapabilities({
      supported: true,
      powerEfficient: true,
    });
    const originalDescriptor = Object.getOwnPropertyDescriptor(
      globalThis,
      'navigator',
    );
    Object.defineProperty(globalThis, 'navigator', {
      value: { mediaCapabilities: capabilities },
      configurable: true,
      writable: true,
    });
    try {
      const result = await probeHevcHardwareSupport();
      assert.equal(result.hevcSupported, true);
      assert.equal(calls.length, 1);
      assert.equal(calls[0]?.video.contentType, HEVC_CODEC);
    } finally {
      if (originalDescriptor) {
        Object.defineProperty(globalThis, 'navigator', originalDescriptor);
      } else {
        Reflect.deleteProperty(globalThis, 'navigator');
      }
    }
  });

  it('degrades when navigator exists without mediaCapabilities', async () => {
    const originalDescriptor = Object.getOwnPropertyDescriptor(
      globalThis,
      'navigator',
    );
    Object.defineProperty(globalThis, 'navigator', {
      value: {},
      configurable: true,
      writable: true,
    });
    try {
      const result = await probeHevcHardwareSupport();
      assert.equal(result.hevcSupported, false);
      assert.match(result.reason, /MediaCapabilities/);
    } finally {
      if (originalDescriptor) {
        Object.defineProperty(globalThis, 'navigator', originalDescriptor);
      } else {
        Reflect.deleteProperty(globalThis, 'navigator');
      }
    }
  });

  it('catches decodingInfo rejections and returns a safe fallback reason', async () => {
    const { capabilities } = makeCapabilities(async () => {
      throw new Error('NotAllowedError: probe blocked');
    });
    const result = await probeHevcHardwareSupport({
      mediaCapabilities: capabilities,
    });

    assert.equal(result.hevcSupported, false);
    assert.equal(result.supported, false);
    assert.equal(result.powerEfficient, false);
    assert.match(result.reason, /probe failed/i);
    assert.match(result.reason, /NotAllowedError: probe blocked/);
    assert.equal(selectPreferredCodec(result, true), 'h264');
  });

  it('catches synchronous decodingInfo throws', async () => {
    const capabilities: MediaCapabilitiesLike = {
      decodingInfo() {
        throw new Error('sync failure');
      },
    };
    const result = await probeHevcHardwareSupport({
      mediaCapabilities: capabilities,
    });
    assert.equal(result.hevcSupported, false);
    assert.match(result.reason, /sync failure/);
  });
});

describe('selectPreferredCodec', () => {
  const supportedResult: HevcProbeResult = {
    hevcSupported: true,
    supported: true,
    powerEfficient: true,
    reason: 'hardware',
    codec: HEVC_CODEC,
    configuration: {
      type: 'media-source',
      video: {
        contentType: HEVC_CODEC,
        width: 1920,
        height: 1080,
        bitrate: 6_000_000,
        framerate: 60,
      },
    },
  };
  const unsupportedResult: HevcProbeResult = {
    ...supportedResult,
    hevcSupported: false,
    reason: 'software',
  };

  it('returns h265 only when both hardware probe and BFF flag agree', () => {
    assert.equal(selectPreferredCodec(supportedResult, true), 'h265');
    assert.equal(selectPreferredCodec(supportedResult, false), 'h264');
    assert.equal(selectPreferredCodec(unsupportedResult, true), 'h264');
    assert.equal(selectPreferredCodec(unsupportedResult, false), 'h264');
  });
});
