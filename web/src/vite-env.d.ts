/// <reference types="vite/client" />

interface ImportMetaEnv {
  readonly VITE_API_BASE?: string;
  readonly VITE_WS_BASE?: string;
  readonly VITE_MEDIA_BASE?: string;
  readonly VITE_STATIC_CDN_BASE?: string;
  readonly VITE_VOD_CDN_BASE?: string;
  readonly VITE_IMG_CDN_BASE?: string;
  readonly VITE_QOS_ENABLED?: string;
  /** 设为 '1' 时启用内存 mock，用于没有后端时预览页面 */
  readonly VITE_USE_MOCK?: string;
}

interface ImportMeta {
  readonly env: ImportMetaEnv;
}
