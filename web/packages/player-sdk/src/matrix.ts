import {
  PlayerSDKError,
  type BrowserPlatform,
  type DrmSystem,
  type KernelSelection,
  type PlayerKernel,
  type StreamFormat,
  type StreamMode,
} from './types.ts';

const IOS_DEVICE_REGEX = /iphone|ipad|ipod/i;

export function isSafariPlatform(platform: BrowserPlatform): boolean {
  return platform === 'safari-ios' || platform === 'safari-macos';
}

/**
 * Detect the playback platform bucket from a user agent and touch capability.
 * iPadOS 13+ reports a desktop macOS user agent, so touch points are required
 * to distinguish it from macOS Safari.
 */
export function detectBrowserPlatform(
  userAgent: string,
  maxTouchPoints: number = 0,
): BrowserPlatform {
  const ua = typeof userAgent === 'string' ? userAgent : '';
  const lower = ua.toLowerCase();
  const touchPoints =
    typeof maxTouchPoints === 'number' && Number.isFinite(maxTouchPoints)
      ? maxTouchPoints
      : 0;

  const isMacLike = lower.includes('macintosh') || lower.includes('mac os x');
  if (IOS_DEVICE_REGEX.test(lower) || (isMacLike && touchPoints > 1)) {
    // All iOS browsers (including CriOS/FxiOS) use WebKit and FairPlay.
    return 'safari-ios';
  }

  if (lower.includes('android')) {
    // Covers Android Chrome, Firefox and embedded WebViews.
    return 'android-webview';
  }

  if (isMacLike) {
    const isSafari =
      lower.includes('safari') &&
      !lower.includes('chrome') &&
      !lower.includes('chromium') &&
      !lower.includes('crios') &&
      !lower.includes('edg/') &&
      !lower.includes('edge/') &&
      !lower.includes('firefox') &&
      !lower.includes('fxios') &&
      !lower.includes('opr/');
    if (isSafari) {
      return 'safari-macos';
    }
    if (lower.includes('firefox') || lower.includes('fxios')) {
      return 'pc-firefox';
    }
    return 'pc-chromium';
  }

  if (lower.includes('firefox') || lower.includes('fxios')) {
    return 'pc-firefox';
  }

  // Chrome / Edge / Chromium and unknown desktop user agents use the
  // Chromium/MSE playback path by default.
  return 'pc-chromium';
}

function unsupported(
  platform: BrowserPlatform,
  mode: StreamMode,
  formats: readonly StreamFormat[],
): PlayerSDKError {
  const listed = formats.length > 0 ? formats.join(', ') : 'none';
  return new PlayerSDKError(
    `No compatible player route for platform="${platform}", mode="${mode}", formats=[${listed}]`,
    {
      code: 'UNSUPPORTED_FORMAT',
      fatal: true,
      context: 'selectPlayerKernel',
    },
  );
}

function pickFirstAvailable(
  formats: ReadonlySet<StreamFormat>,
  preference: readonly StreamFormat[],
): StreamFormat | null {
  for (const format of preference) {
    if (formats.has(format)) {
      return format;
    }
  }
  return null;
}

/**
 * Route a stream to a player kernel based on platform, stream mode and the
 * formats offered by the backend.
 *
 * Key invariants:
 * - iOS/macOS Safari never selects `mpegts` (HTTP-FLV is unsupported there).
 * - Safari VOD uses HLS + FairPlay via Shaka (native HLS is the live path and
 *   acts as the browser fallback through `NativeHlsAdapter`).
 * - PC live prefers `mpegts` (HTTP-FLV), falling back to hls.js.
 */
export function selectPlayerKernel(
  platform: BrowserPlatform,
  mode: StreamMode,
  availableFormats: readonly StreamFormat[],
): KernelSelection {
  const formats = new Set<StreamFormat>(availableFormats ?? []);

  if (isSafariPlatform(platform)) {
    if (mode === 'vod') {
      if (formats.has('hls')) {
        return {
          kernel: 'shaka',
          format: 'hls',
          drmSystem: 'fairplay',
        };
      }
      // Safari VOD is specified as HLS + FairPlay. DASH/FLV-only sources have
      // no valid Safari route, so fail loudly instead of silently choosing
      // an incompatible kernel.
      throw unsupported(platform, mode, availableFormats);
    }

    if (formats.has('hls')) {
      // Native HLS is required for Safari live (LL-HLS fMP4); never mpegts.
      return {
        kernel: 'native-hls',
        format: 'hls',
        drmSystem: 'none',
      };
    }
    throw unsupported(platform, mode, availableFormats);
  }

  if (mode === 'vod') {
    const format = pickFirstAvailable(formats, ['dash', 'hls']);
    if (!format) {
      // FLV is a low-latency live transport and is not a VOD route.
      throw unsupported(platform, mode, availableFormats);
    }
    return {
      kernel: 'shaka',
      format,
      drmSystem: 'widevine',
    };
  }

  // Live streams on Android prefer LL-HLS (hls.js); PC browsers prefer
  // low-latency HTTP-FLV (mpegts.js).
  if (platform === 'android-webview') {
    const format = pickFirstAvailable(formats, ['hls', 'flv', 'dash']);
    if (!format) {
      throw unsupported(platform, mode, availableFormats);
    }
    if (format === 'hls') {
      return { kernel: 'hls', format, drmSystem: 'none' };
    }
    if (format === 'flv') {
      return { kernel: 'mpegts', format, drmSystem: 'none' };
    }
    return { kernel: 'shaka', format, drmSystem: 'none' };
  }

  const format = pickFirstAvailable(formats, ['flv', 'hls', 'dash']);
  if (!format) {
    throw unsupported(platform, mode, availableFormats);
  }
  const kernelByFormat: Record<StreamFormat, PlayerKernel> = {
    flv: 'mpegts',
    hls: 'hls',
    dash: 'shaka',
  };
  const drmSystem: DrmSystem = 'none';
  return {
    kernel: kernelByFormat[format],
    format,
    drmSystem,
  };
}
