import type { LiveRoom, VideoAsset, VideoStatus } from './types.ts';
import { hashString } from './format.ts';

export type CategoryId = 'all' | 'hot' | 'pk' | 'cinema' | 'music' | 'tech';

export interface CategoryOption {
  id: CategoryId;
  label: string;
}

export const CATEGORIES: readonly CategoryOption[] = [
  { id: 'all', label: '全部' },
  { id: 'hot', label: '热门直播' },
  { id: 'pk', label: '连麦PK' },
  { id: 'cinema', label: '4K影院' },
  { id: 'music', label: '音乐现场' },
  { id: 'tech', label: '科技前沿' },
];

export type CoverScene =
  | 'stage'
  | 'city'
  | 'music'
  | 'tech'
  | 'radio'
  | 'space'
  | 'concert'
  | 'racing'
  | 'console'
  | 'planet'
  | 'nebula'
  | 'ocean';

export interface CoverSpec {
  scene: CoverScene;
  hue: number;
  accent: string;
  secondary: string;
  seed: string;
}

export interface DemoLiveRoom {
  id: string;
  roomId: string;
  title: string;
  anchor: string;
  avatarHue: number;
  viewers: number;
  category: CategoryId;
  tags: string[];
  cover: CoverSpec;
  isPk: boolean;
  featured?: boolean;
}

export interface DemoVodAsset {
  id: string;
  title: string;
  seriesName?: string;
  durationSec: number;
  category: CategoryId;
  tags: string[];
  views: number;
  rating: number;
  year: number;
  description: string;
  episodes: number;
  defaultEpisode: number;
  cover: CoverSpec;
  drm: boolean;
  resolution: string;
}

export interface HeroCamera {
  id: string;
  label: string;
  scene: CoverScene;
  accent: string;
}

export interface HeroSlide {
  id: string;
  title: string;
  subtitle: string;
  description: string;
  viewers: number;
  roomId: string;
  tags: string[];
  cameras: HeroCamera[];
}

export type GiftIconKey = 'heart' | 'mic' | 'crown' | 'rocket' | 'diamond' | 'car' | 'coins';

export interface GiftItem {
  id: string;
  name: string;
  priceCents: number;
  icon: GiftIconKey;
  color: string;
  highValue?: boolean;
}

export interface LiveCardModel {
  id: string;
  roomId: string;
  title: string;
  anchor: string;
  viewers: number;
  category: CategoryId;
  tags: string[];
  cover: CoverSpec;
  isPk: boolean;
  source: 'backend' | 'demo';
  liveStatus: string;
  isNew?: boolean;
}

export interface VodCardModel {
  id: string;
  title: string;
  durationSec: number;
  category: CategoryId;
  tags: string[];
  views: number;
  rating: number;
  year: number;
  cover: CoverSpec;
  /** Real MinIO cover URL when available (`/vod-media/...`). */
  coverImageUrl?: string;
  resolution: string;
  drm: boolean;
  source: 'backend' | 'demo';
  status: VideoStatus;
  statusLabel: string;
  isNew?: boolean;
}

/* -------------------------------------------------------------------------- */
/* Curated demo catalog (ensures the lobby is full without backend assets)     */
/* -------------------------------------------------------------------------- */

export const DEMO_LIVE_ROOMS: readonly DemoLiveRoom[] = [
  {
    id: 'demo-live-neon',
    roomId: 'room_882940',
    title: '霓虹序曲：城市巡游',
    anchor: '城市探索者',
    avatarHue: 330,
    viewers: 34000,
    category: 'hot',
    tags: ['城市', '夜游'],
    cover: { scene: 'city', hue: 318, accent: '#E11D48', secondary: '#06B6D4', seed: 'neon-city' },
    isPk: false,
  },
  {
    id: 'demo-live-folk',
    roomId: 'room_882942',
    title: '独立音乐人现场弹唱',
    anchor: '弦音少年',
    avatarHue: 28,
    viewers: 58000,
    category: 'music',
    tags: ['民谣', '弹唱'],
    cover: { scene: 'music', hue: 26, accent: '#F59E0B', secondary: '#E11D48', seed: 'folk-acoustic' },
    isPk: false,
  },
  {
    id: 'demo-live-ai',
    roomId: 'room_882943',
    title: 'AI 硬件发布会直击',
    anchor: '极客科技',
    avatarHue: 220,
    viewers: 82000,
    category: 'tech',
    tags: ['AI', '发布会'],
    cover: { scene: 'tech', hue: 222, accent: '#06B6D4', secondary: '#6366F1', seed: 'ai-keynote' },
    isPk: false,
  },
  {
    id: 'demo-live-radio',
    roomId: 'room_882944',
    title: '午夜电台 · 城市漫游',
    anchor: '晚安DJ',
    avatarHue: 268,
    viewers: 21000,
    category: 'music',
    tags: ['电台', '陪伴'],
    cover: { scene: 'radio', hue: 264, accent: '#A855F7', secondary: '#06B6D4', seed: 'midnight-radio' },
    isPk: false,
  },
  {
    id: 'demo-live-pk',
    roomId: 'room_882941',
    title: '深夜巅峰连麦 · 声优PK对决',
    anchor: '林晨',
    avatarHue: 350,
    viewers: 106000,
    category: 'pk',
    tags: ['连麦PK', '声优'],
    cover: { scene: 'stage', hue: 345, accent: '#E11D48', secondary: '#06B6D4', seed: 'voice-pk' },
    isPk: true,
    featured: true,
  },
  {
    id: 'demo-live-rock',
    roomId: 'room_882945',
    title: '摇滚音乐节现场',
    anchor: '星空LIVE',
    avatarHue: 300,
    viewers: 115000,
    category: 'music',
    tags: ['摇滚', '音乐节'],
    cover: { scene: 'concert', hue: 300, accent: '#E11D48', secondary: '#06B6D4', seed: 'rock-festival' },
    isPk: false,
  },
  {
    id: 'demo-live-race',
    roomId: 'room_882946',
    title: '极限赛车决赛实况',
    anchor: '竞速联盟',
    avatarHue: 200,
    viewers: 46000,
    category: 'hot',
    tags: ['赛车', '决赛'],
    cover: { scene: 'racing', hue: 206, accent: '#06B6D4', secondary: '#E11D48', seed: 'racing-final' },
    isPk: false,
  },
  {
    id: 'demo-live-cohost',
    roomId: 'room_882947',
    title: '双人连麦 · 深夜对谈',
    anchor: '初夏',
    avatarHue: 340,
    viewers: 32000,
    category: 'pk',
    tags: ['连麦', '对谈'],
    cover: { scene: 'stage', hue: 332, accent: '#E11D48', secondary: '#06B6D4', seed: 'cohost-talk' },
    isPk: true,
  },
  {
    id: 'demo-live-finals',
    roomId: 'room_882948',
    title: '巅峰之夜 · 全球总决赛',
    anchor: 'STREAMING 官方',
    avatarHue: 348,
    viewers: 128000,
    category: 'pk',
    tags: ['总决赛', '多机位'],
    cover: { scene: 'stage', hue: 348, accent: '#E11D48', secondary: '#06B6D4', seed: 'grand-finals' },
    isPk: true,
    featured: true,
  },
  {
    id: 'demo-live-jazz',
    roomId: 'room_882949',
    title: '午夜爵士现场 · 都市夜未眠',
    anchor: 'Blue Note 乐团',
    avatarHue: 42,
    viewers: 64000,
    category: 'music',
    tags: ['爵士', '现场'],
    cover: { scene: 'music', hue: 44, accent: '#F59E0B', secondary: '#6366F1', seed: 'jazz-night' },
    isPk: false,
  },
];

export const DEFAULT_DEMO_ROOM_ID = 'room_882941';

export const HERO_SLIDES: readonly HeroSlide[] = [
  {
    id: 'hero-finals',
    title: '巅峰之夜 · 全球总决赛',
    subtitle: '年度巅峰对决震撼开启，群星璀璨，多机位超清实时转播',
    description: '多机位 4K HDR 转播 · 低延迟连麦 PK · 实时弹幕互动',
    viewers: 128000,
    roomId: 'room_882948',
    tags: ['全球总决赛', '多机位', '4K HDR'],
    cameras: [
      { id: 'cam-01', label: 'CAM 01 | 主舞台', scene: 'stage', accent: '#E11D48' },
      { id: 'cam-02', label: 'CAM 02 | 追光席', scene: 'concert', accent: '#06B6D4' },
      { id: 'cam-05', label: 'CAM 05 | 观众席', scene: 'city', accent: '#A855F7' },
    ],
  },
  {
    id: 'hero-jazz',
    title: '午夜爵士现场 · 都市夜未眠',
    subtitle: '沉浸式多机位爵士现场，4K HDR 与杜比全景声',
    description: '萨克斯与钢琴即兴对话 · 城市天际线实景舞台',
    viewers: 64000,
    roomId: 'room_882949',
    tags: ['爵士现场', '4K HDR', '杜比音效'],
    cameras: [
      { id: 'cam-01', label: 'CAM 01 | 舞台全景', scene: 'music', accent: '#F59E0B' },
      { id: 'cam-02', label: 'CAM 02 | 钢琴特写', scene: 'radio', accent: '#A855F7' },
      { id: 'cam-03', label: 'CAM 03 | 城市夜景', scene: 'city', accent: '#06B6D4' },
    ],
  },
  {
    id: 'hero-racing',
    title: '极速赛场 · 年度冠军赛',
    subtitle: '多视角低延迟转播，实时遥测与车手第一视角',
    description: '4K HDR 高帧率 · 0.8s 低延迟 · 车载多机位',
    viewers: 92000,
    roomId: 'room_882946',
    tags: ['年度冠军赛', '车载机位', '低延迟'],
    cameras: [
      { id: 'cam-01', label: 'CAM 01 | 赛道全景', scene: 'racing', accent: '#06B6D4' },
      { id: 'cam-02', label: 'CAM 02 | 车载视角', scene: 'city', accent: '#E11D48' },
      { id: 'cam-03', label: 'CAM 03 | 维修区', scene: 'tech', accent: '#6366F1' },
    ],
  },
];

export const DEMO_VOD_ASSETS: readonly DemoVodAsset[] = [
  {
    id: 'vod_demo_makeine',
    title: '《败犬女主太多了！》',
    seriesName: '《败犬女主太多了！》',
    durationSec: 1440,
    category: 'cinema',
    tags: ['本地真实片源 · 12 集', '动画', '12 集', '本地 MP4'],
    views: 524000,
    rating: 9.3,
    year: 2024,
    description:
      '本地真实片源 D:\\MakeHeroine_MP4\\1.mp4 ~ 12.mp4，共 12 集。支持 HTTP 206 分片流式播放、真实进度拖拽与倍速/字幕切换，无本地文件时自动回退 Canvas 演示流。',
    episodes: 12,
    defaultEpisode: 1,
    cover: { scene: 'music', hue: 338, accent: '#E11D48', secondary: '#06B6D4', seed: 'makeine-local-12' },
    drm: false,
    resolution: '1080P',
  },
  {
    id: 'vod_demo_star_03',
    title: '星际纪元：第03集 深渊回响',
    seriesName: '星际纪元',
    durationSec: 3520,
    category: 'cinema',
    tags: ['4K UHD', 'H.265', 'DRM加密', '杜比音效'],
    views: 1284000,
    rating: 9.2,
    year: 2026,
    description:
      '轨道任务进入关键阶段，科考队在深空异常区域遭遇前所未有的引力共振与未知讯号，第03集揭示深渊底层的回响秘密。',
    episodes: 24,
    defaultEpisode: 3,
    cover: { scene: 'planet', hue: 208, accent: '#06B6D4', secondary: '#6366F1', seed: 'star-ep03' },
    drm: true,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_star_04',
    title: '星际纪元：第04集 视界边缘',
    seriesName: '星际纪元',
    durationSec: 3180,
    category: 'cinema',
    tags: ['4K UHD', 'H.265', 'DRM加密'],
    views: 982000,
    rating: 9.3,
    year: 2026,
    description: '视界边缘信号突然增强，科考队必须在轨道衰减前完成最后的引力测绘。',
    episodes: 24,
    defaultEpisode: 4,
    cover: { scene: 'space', hue: 198, accent: '#06B6D4', secondary: '#E11D48', seed: 'star-ep04' },
    drm: true,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_interstellar',
    title: '经典科幻《星际穿越》',
    durationSec: 9160,
    category: 'cinema',
    tags: ['4K HDR', '杜比音效', '经典重映'],
    views: 4200000,
    rating: 9.6,
    year: 2014,
    description: '当人类文明面临生存危机，一支探险队穿越虫洞寻找新的家园与时间的答案。',
    episodes: 1,
    defaultEpisode: 1,
    cover: { scene: 'space', hue: 214, accent: '#06B6D4', secondary: '#F59E0B', seed: 'interstellar' },
    drm: false,
    resolution: '4K HDR',
  },
  {
    id: 'vod_demo_return_earth',
    title: '重返地球：黎明前夕',
    durationSec: 3125,
    category: 'cinema',
    tags: ['4K UHD', 'H.265', 'DRM加密'],
    views: 892000,
    rating: 8.9,
    year: 2026,
    description: '最后一班返航飞船穿越电离风暴，黎明前的抉择将改变地表幸存者的命运。',
    episodes: 12,
    defaultEpisode: 1,
    cover: { scene: 'planet', hue: 28, accent: '#F59E0B', secondary: '#06B6D4', seed: 'return-earth' },
    drm: true,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_deep_space',
    title: '深空探险：引力奇点',
    durationSec: 2670,
    category: 'cinema',
    tags: ['4K UHD', 'H.265', 'DRM加密'],
    views: 641000,
    rating: 8.7,
    year: 2026,
    description: '探测器坠入引力奇点边缘，传回人类从未见过的深空影像。',
    episodes: 1,
    defaultEpisode: 1,
    cover: { scene: 'nebula', hue: 268, accent: '#A855F7', secondary: '#E11D48', seed: 'gravity-singularity' },
    drm: true,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_galaxy',
    title: '银河航线：终极跃迁',
    durationSec: 3680,
    category: 'cinema',
    tags: ['4K UHD', 'H.265', 'DRM加密'],
    views: 1057000,
    rating: 9.0,
    year: 2026,
    description: '银河航线全线贯通，跃迁引擎启动前的最后七十二小时。',
    episodes: 16,
    defaultEpisode: 1,
    cover: { scene: 'nebula', hue: 226, accent: '#6366F1', secondary: '#06B6D4', seed: 'galaxy-warp' },
    drm: true,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_neon_rain',
    title: '暗夜星河：终极版导演剪辑',
    durationSec: 5520,
    category: 'cinema',
    tags: ['4K HDR', 'H.265', 'DRM保护'],
    views: 680000,
    rating: 9.1,
    year: 2025,
    description: '霓虹雨夜中的赛博都市，一名记忆修复师追查失踪的星河档案。',
    episodes: 1,
    defaultEpisode: 1,
    cover: { scene: 'city', hue: 312, accent: '#E11D48', secondary: '#06B6D4', seed: 'night-galaxy' },
    drm: true,
    resolution: '4K HDR',
  },
  {
    id: 'vod_demo_console',
    title: '次世代主机深度评测',
    durationSec: 1458,
    category: 'tech',
    tags: ['4K', '硬件评测', 'H.265'],
    views: 512000,
    rating: 8.8,
    year: 2026,
    description: '拆解、散热、实机帧率测试，全面解读次世代主机性能边界。',
    episodes: 1,
    defaultEpisode: 1,
    cover: { scene: 'console', hue: 262, accent: '#06B6D4', secondary: '#E11D48', seed: 'next-gen-console' },
    drm: false,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_ai_launch',
    title: 'AI 硬件发布会全程回放',
    durationSec: 4800,
    category: 'tech',
    tags: ['AI', '4K', '发布会'],
    views: 386000,
    rating: 8.5,
    year: 2026,
    description: '新一代端侧 AI 芯片与多模态硬件全家桶完整发布回顾。',
    episodes: 1,
    defaultEpisode: 1,
    cover: { scene: 'tech', hue: 218, accent: '#06B6D4', secondary: '#6366F1', seed: 'ai-hardware' },
    drm: false,
    resolution: '4K UHD',
  },
  {
    id: 'vod_demo_rock_fest',
    title: '星际音乐节 4K 全程实录',
    durationSec: 7200,
    category: 'music',
    tags: ['4K HDR', '音乐节', '杜比音效'],
    views: 723000,
    rating: 9.0,
    year: 2026,
    description: '连续两日星际音乐节主舞台全程实录，多机位与现场环绕声。',
    episodes: 1,
    defaultEpisode: 1,
    cover: { scene: 'concert', hue: 304, accent: '#E11D48', secondary: '#06B6D4', seed: 'interstellar-fest' },
    drm: false,
    resolution: '4K HDR',
  },
];

export const GIFT_CATALOG: readonly GiftItem[] = [
  { id: 'heart', name: '心动', priceCents: 100, icon: 'heart', color: '#E11D48' },
  { id: 'mic', name: '麦克风', priceCents: 1000, icon: 'mic', color: '#06B6D4' },
  { id: 'crown', name: '皇冠', priceCents: 5200, icon: 'crown', color: '#F59E0B' },
  { id: 'rocket', name: '火箭', priceCents: 18800, icon: 'rocket', color: '#E11D48', highValue: true },
  { id: 'diamond', name: '钻石', priceCents: 52000, icon: 'diamond', color: '#38BDF8', highValue: true },
  { id: 'car', name: '跑车', priceCents: 131400, icon: 'car', color: '#E11D48', highValue: true },
  { id: 'coins', name: '金币', priceCents: 2500, icon: 'coins', color: '#FBBF24' },
];

/* -------------------------------------------------------------------------- */
/* Lookup + merge helpers (unit tested)                                        */
/* -------------------------------------------------------------------------- */

export function findDemoLiveRoom(roomId: string): DemoLiveRoom | undefined {
  return DEMO_LIVE_ROOMS.find((room) => room.roomId === roomId);
}

export function findDemoVod(videoId: string): DemoVodAsset | undefined {
  return DEMO_VOD_ASSETS.find((item) => item.id === videoId);
}

export function findHeroSlideByRoomId(roomId: string): HeroSlide | undefined {
  return HERO_SLIDES.find((slide) => slide.roomId === roomId);
}

function deterministicScene(seed: string, accent?: string): CoverSpec {
  const scenes: CoverScene[] = ['stage', 'city', 'space', 'music', 'tech', 'concert', 'nebula', 'planet'];
  const hash = hashString(seed);
  const hue = hash % 360;
  return {
    scene: scenes[hash % scenes.length] ?? 'stage',
    hue,
    accent: accent ?? (hue > 180 ? '#06B6D4' : '#E11D48'),
    secondary: hue > 180 ? '#E11D48' : '#6366F1',
    seed,
  };
}

export function videoStatusLabel(status: VideoStatus, auditStatus?: string): string {
  switch (status) {
    case 'ready':
      return '已上架';
    case 'transcoding':
      return '转码中';
    case 'uploading':
      return '上传中';
    case 'auditing':
      return '审核中';
    case 'blocked':
      return '已拦截';
    case 'failed':
      return '转码失败';
    default:
      return auditStatus === 'pending' ? '审核中' : '处理中';
  }
}

export function liveRoomToCard(room: LiveRoom): LiveCardModel {
  const seed = room.roomId || room.title;
  const hash = hashString(seed);
  const titleHasPk = /PK|连麦|对决/i.test(room.title);
  const cover: CoverSpec = titleHasPk
    ? { scene: 'stage', hue: 344, accent: '#E11D48', secondary: '#06B6D4', seed }
    : deterministicScene(seed);
  const viewers = 12000 + (hash % 88000);
  return {
    id: `backend-live-${room.roomId}`,
    roomId: room.roomId,
    title: room.title || '未命名直播间',
    anchor: room.anchorUid && room.anchorUid !== 'guest' ? room.anchorUid : '主播',
    viewers,
    category: titleHasPk ? 'pk' : 'hot',
    tags: titleHasPk ? ['连麦PK', '新开播'] : ['直播', '新开播'],
    cover,
    isPk: titleHasPk,
    source: 'backend',
    liveStatus: room.status,
    isNew: true,
  };
}

export function demoLiveRoomToCard(room: DemoLiveRoom): LiveCardModel {
  return {
    id: room.id,
    roomId: room.roomId,
    title: room.title,
    anchor: room.anchor,
    viewers: room.viewers,
    category: room.category,
    tags: room.tags,
    cover: room.cover,
    isPk: room.isPk,
    source: 'demo',
    liveStatus: 'live',
  };
}

export function mergeLiveCards(
  backendRooms: readonly LiveRoom[],
  demoRooms: readonly DemoLiveRoom[] = DEMO_LIVE_ROOMS,
): LiveCardModel[] {
  const seen = new Set<string>();
  const backendCards: LiveCardModel[] = [];
  for (const room of backendRooms) {
    if (room.roomId === '' || seen.has(room.roomId)) {
      continue;
    }
    seen.add(room.roomId);
    backendCards.push(liveRoomToCard(room));
  }
  const demoCards: LiveCardModel[] = [];
  for (const room of demoRooms) {
    if (room.roomId === '' || seen.has(room.roomId)) {
      continue;
    }
    seen.add(room.roomId);
    demoCards.push(demoLiveRoomToCard(room));
  }
  return [...backendCards, ...demoCards];
}

export function videoAssetToCard(video: VideoAsset): VodCardModel {
  const seed = video.videoId || video.title;
  const durationSec = video.durationMs > 0 ? Math.round(video.durationMs / 1000) : 2580 + (hashString(seed) % 1800);
  const hash = hashString(video.title || seed);
  const statusLabel = videoStatusLabel(video.status, video.auditStatus);
  return {
    id: video.videoId,
    title: video.title || '未命名视频',
    durationSec,
    category: /AI|科技|发布会|评测/.test(video.title) ? 'tech' : 'cinema',
    tags: [
      '4K UHD',
      video.drmEnabled ? 'DRM' : 'H.265',
      video.status === 'ready' ? '已就绪' : statusLabel,
    ],
    views: 30000 + (hash % 500000),
    rating: 8.5 + (hash % 10) / 10,
    year: new Date((video.createdAtUnix || Math.floor(Date.now() / 1000)) * 1000).getFullYear() || 2026,
    cover: deterministicScene(seed, video.drmEnabled ? '#06B6D4' : undefined),
    coverImageUrl: video.coverUrl,
    resolution: '4K UHD',
    drm: video.drmEnabled,
    source: 'backend',
    status: video.status,
    statusLabel,
    isNew: true,
  };
}

export function demoVodToCard(asset: DemoVodAsset): VodCardModel {
  return {
    id: asset.id,
    title: asset.title,
    durationSec: asset.durationSec,
    category: asset.category,
    tags: asset.tags,
    views: asset.views,
    rating: asset.rating,
    year: asset.year,
    cover: asset.cover,
    resolution: asset.resolution,
    drm: asset.drm,
    source: 'demo',
    status: 'ready',
    statusLabel: '已上架',
  };
}

export function mergeVodCards(
  backendVideos: readonly VideoAsset[],
  demoAssets: readonly DemoVodAsset[] = DEMO_VOD_ASSETS,
): VodCardModel[] {
  const seen = new Set<string>();
  const backendCards: VodCardModel[] = [];
  for (const video of backendVideos) {
    if (video.videoId === '' || seen.has(video.videoId)) {
      continue;
    }
    seen.add(video.videoId);
    backendCards.push(videoAssetToCard(video));
  }
  const demoCards: VodCardModel[] = [];
  for (const asset of demoAssets) {
    if (asset.id === '' || seen.has(asset.id)) {
      continue;
    }
    seen.add(asset.id);
    demoCards.push(demoVodToCard(asset));
  }
  return [...backendCards, ...demoCards];
}

export function filterCards<T extends { category: CategoryId; title: string; tags: string[] }>(
  items: readonly T[],
  category: CategoryId,
  query = '',
): T[] {
  const normalizedQuery = query.trim().toLowerCase();
  return items.filter((item) => {
    const categoryOk =
      category === 'all' ||
      item.category === category ||
      (category === 'music' && item.tags.some((tag) => /音乐|爵士|弹唱|摇滚|电台/.test(tag))) ||
      (category === 'cinema' && item.tags.some((tag) => /4K|DRM|H\.265/.test(tag))) ||
      (category === 'tech' && item.tags.some((tag) => /AI|科技|硬件|发布会/.test(tag)));
    if (!categoryOk) {
      return false;
    }
    if (normalizedQuery === '') {
      return true;
    }
    const haystack = `${item.title} ${item.tags.join(' ')}`.toLowerCase();
    return haystack.includes(normalizedQuery);
  });
}

export function getEpisodeDuration(asset: DemoVodAsset, episode: number): number {
  const delta = (hashString(`${asset.id}-${episode}`) % 241) - 120;
  return Math.max(600, asset.durationSec + delta);
}

export function getEpisodeTitle(asset: DemoVodAsset, episode: number): string {
  if (asset.episodes <= 1) {
    return asset.title;
  }
  if (episode === asset.defaultEpisode && asset.seriesName) {
    return asset.title;
  }
  const ep = String(episode).padStart(2, '0');
  return `${asset.seriesName ?? asset.title}：第${ep}集`;
}

export function getRelatedVodIds(videoId: string, count = 4): DemoVodAsset[] {
  return DEMO_VOD_ASSETS.filter((item) => item.id !== videoId).slice(0, count);
}
