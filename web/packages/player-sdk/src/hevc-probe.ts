/**
 * HEVC (H.265) hardware decoding capability probe for REQ-4.3.
 *
 * The probe only enables H.265 when the browser reports both `supported` and
 * `powerEfficient` through `MediaCapabilities.decodingInfo()`. Software-only
 * decoding (`powerEfficient === false`) is rejected to avoid battery drain and
 * thermal throttling on client devices.
 *
 * The module is DOM-free and accepts an injected MediaCapabilities
 * implementation so it can be unit-tested deterministically in Node.
 */

export const HEVC_CODEC = 'video/mp4; codecs="hvc1.1.6.L120.90"';

export const DEFAULT_HEVC_PROBE_PROFILE = {
  width: 1920,
  height: 1080,
  bitrate: 6_000_000,
  framerate: 60,
} as const;

export interface HevcProbeVideoConfiguration {
  contentType: string;
  width: number;
  height: number;
  bitrate: number;
  framerate: number;
}

export interface HevcDecodingConfiguration {
  type: 'media-source';
  video: HevcProbeVideoConfiguration;
}

export interface MediaCapabilitiesDecodingInfo {
  supported: boolean;
  smooth?: boolean;
  powerEfficient: boolean;
}

export interface MediaCapabilitiesLike {
  decodingInfo(
    configuration: HevcDecodingConfiguration,
  ): Promise<MediaCapabilitiesDecodingInfo>;
}

export interface HevcProbeOptions {
  /**
   * Injectable MediaCapabilities implementation. When omitted, the global
   * `navigator.mediaCapabilities` is used; pass `null` to simulate absence.
   */
  mediaCapabilities?: MediaCapabilitiesLike | null;
  width?: number;
  height?: number;
  bitrate?: number;
  framerate?: number;
}

export interface HevcProbeResult {
  /** True only when supported === true && powerEfficient === true. */
  hevcSupported: boolean;
  /** Raw `decodingInfo().supported` flag. */
  supported: boolean;
  /** Raw `decodingInfo().powerEfficient` flag. */
  powerEfficient: boolean;
  /** Human-readable explanation suitable for logs and QoE reporting. */
  reason: string;
  /** Codec string that was probed. */
  codec: string;
  /** Full decoding configuration passed to `decodingInfo()`. */
  configuration: HevcDecodingConfiguration;
}

export type PreferredCodec = 'h265' | 'h264';

export const HEVC_PROBE_REASONS = {
  hardwareSupported:
    'HEVC hardware decoding supported (supported=true, powerEfficient=true)',
  mediaCapabilitiesUnavailable:
    'MediaCapabilities API is unavailable; cannot verify HEVC hardware decoding',
  decodingNotSupported: `HEVC decoding is not supported for ${HEVC_CODEC}`,
  softwareOnly:
    'HEVC is only supported via software decoding (powerEfficient=false); disabled to avoid battery drain and thermal throttling',
  probeFailed: 'HEVC capability probe failed',
} as const;

function resolveMediaCapabilities(
  options: HevcProbeOptions,
): MediaCapabilitiesLike | null {
  let candidate: unknown;
  if ('mediaCapabilities' in options) {
    candidate = options.mediaCapabilities;
  } else {
    const nav = (
      globalThis as unknown as {
        navigator?: { mediaCapabilities?: unknown };
      }
    ).navigator;
    candidate = nav?.mediaCapabilities;
  }
  if (candidate === null || candidate === undefined) {
    return null;
  }
  const capabilities = candidate as MediaCapabilitiesLike;
  if (typeof capabilities.decodingInfo !== 'function') {
    return null;
  }
  return capabilities;
}

function buildDecodingConfiguration(
  options: HevcProbeOptions,
): HevcDecodingConfiguration {
  return {
    type: 'media-source',
    video: {
      contentType: HEVC_CODEC,
      width: options.width ?? DEFAULT_HEVC_PROBE_PROFILE.width,
      height: options.height ?? DEFAULT_HEVC_PROBE_PROFILE.height,
      bitrate: options.bitrate ?? DEFAULT_HEVC_PROBE_PROFILE.bitrate,
      framerate: options.framerate ?? DEFAULT_HEVC_PROBE_PROFILE.framerate,
    },
  };
}

/**
 * Probes whether the current browser can decode HEVC in hardware.
 * Never throws: API absence, rejections, and non-hardware results degrade to
 * `hevcSupported: false` with a descriptive `reason`.
 */
export async function probeHevcHardwareSupport(
  options: HevcProbeOptions = {},
): Promise<HevcProbeResult> {
  const configuration = buildDecodingConfiguration(options);
  const base = {
    supported: false,
    powerEfficient: false,
    codec: HEVC_CODEC,
    configuration,
  };

  const capabilities = resolveMediaCapabilities(options);
  if (!capabilities) {
    return {
      ...base,
      hevcSupported: false,
      reason: HEVC_PROBE_REASONS.mediaCapabilitiesUnavailable,
    };
  }

  try {
    const info = await capabilities.decodingInfo(configuration);
    const supported = info?.supported === true;
    const powerEfficient = info?.powerEfficient === true;
    if (!supported) {
      return {
        ...base,
        supported: false,
        powerEfficient,
        hevcSupported: false,
        reason: HEVC_PROBE_REASONS.decodingNotSupported,
      };
    }
    if (!powerEfficient) {
      return {
        ...base,
        supported: true,
        powerEfficient: false,
        hevcSupported: false,
        reason: HEVC_PROBE_REASONS.softwareOnly,
      };
    }
    return {
      ...base,
      supported: true,
      powerEfficient: true,
      hevcSupported: true,
      reason: HEVC_PROBE_REASONS.hardwareSupported,
    };
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    return {
      ...base,
      hevcSupported: false,
      reason: `${HEVC_PROBE_REASONS.probeFailed}: ${detail}`,
    };
  }
}

/**
 * Combines the browser hardware probe with the BFF hot-config flag.
 * H.265 is selected only when both sides agree; otherwise H.264 is used.
 */
export function selectPreferredCodec(
  hevcProbeResult: HevcProbeResult,
  bffHevcEnabled: boolean,
): PreferredCodec {
  return bffHevcEnabled === true && hevcProbeResult.hevcSupported === true
    ? 'h265'
    : 'h264';
}
