import type { AxiosAdapter, AxiosInstance } from 'axios';

/**
 * 极简 mock：只在 `VITE_USE_MOCK=1` 时替换 axios 的 adapter。
 *
 * 为什么不用 MSW：MSW 要拉 service worker 与额外依赖，而这一阶段只需要
 * “没有后端也能看到首页/播放页”，用 adapter 更轻，联调时天然不会误用。
 * 数据形状与 `docs/接口文档.md` 对齐，接口一改这里要同步（见《开发问题记录》F-001）。
 */
export function installMockAdapter(client: AxiosInstance): void {
  const adapter: AxiosAdapter = async (config) => {
    const url = config.url ?? '';
    const method = (config.method ?? 'get').toUpperCase();
    const body = route(
      url,
      config.params as Record<string, unknown> | undefined,
      method,
      config.data as Record<string, unknown> | undefined,
    );
    return {
      data: body,
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
    };
  };
  client.defaults.adapter = adapter;
}

const categories = [
  { id: 1, name: '动画', sort: 1 },
  { id: 2, name: '游戏', sort: 2 },
  { id: 3, name: '知识', sort: 3 },
  { id: 4, name: '生活', sort: 4 },
  { id: 5, name: '音乐', sort: 5 },
  { id: 6, name: '影视', sort: 6 },
];

const owners = [
  { uid: '1001', nickname: '阿哲今天不熬夜', avatar: '', bio: '全栈折腾日记 / 音视频与前端动效，周更不鸽' },
  { uid: '1002', nickname: '橘子汽水拌饭', avatar: '', bio: '番剧杂谈 / 剪辑与配乐分享，欢迎三连' },
  { uid: '1003', nickname: '木子李的桌面', avatar: '', bio: '数码外设测评 / 桌面改造 / 摄影入门' },
  { uid: '1004', nickname: '南风知我意呀', avatar: '', bio: '周末Vlog / 探店随拍 / 胶片调色' },
];

const videoSeeds = [
  {
    title: '【败犬女主】这分镜和作画张力太离谱了！逐帧拉片看懂青春群像',
    description: '二刷第一集的时候被咖啡厅那段光影和微表情彻底惊艳到了，顺手把几个最戳人的镜头节奏拆出来聊聊。喜欢的话记得点个赞支持一下～',
    tags: ['败犬女主', '新番杂谈', '逐帧拉片'],
    categoryIndex: 0,
    duration: 254,
    views: 48200,
  },
  {
    title: '用 Canvas 复刻秋日森林顶栏动效，顺便聊聊前端渲染性能优化',
    description: '最近把 GiliGili 首页重做了一版，很多弹幕问顶部树影飘落和滚动吸顶怎么写才不掉帧，这期把实现思路顺一遍。',
    tags: ['前端', '动效设计', '性能优化'],
    categoryIndex: 2,
    duration: 412,
    views: 19600,
  },
  {
    title: '300块把吃灰旧手机改造成桌面推流机位！零延迟无线方案实测',
    description: '本来想买采集卡的，结果翻出抽屉里的备用机试了下局域网推流，画质居然比想象中稳不少，附完整推流参数。',
    tags: ['桌面改造', '旧物改造', '直播设备'],
    categoryIndex: 3,
    duration: 368,
    views: 31400,
  },
  {
    title: '周末一个人去海边拍Vlog：带一台卡片机和两块电池就够了',
    description: '周六睡到自然醒临时买票去看海，风有点大但日落特别温柔，祝刷到这个视频的你今天也开心。',
    tags: ['周末Vlog', '海边', '随手拍'],
    categoryIndex: 3,
    duration: 295,
    views: 14200,
  },
  {
    title: '为什么有些独立游戏玩起来特别上头？聊聊打击感与音效反馈',
    description: '同样是命中反馈，为什么有的游戏像切棉花，有的却拳拳到肉？其实七成以上的功劳在顿帧、镜头微震和音频包络。',
    tags: ['独立游戏', '游戏设计', '杂谈'],
    categoryIndex: 1,
    duration: 518,
    views: 27900,
  },
  {
    title: '深夜循环！把这首日系 CityPop 改编成 Lo-Fi 吉他版，适合写代码听',
    description: '关灯之后录的一遍过版本，加了一点黑胶底噪和雨声采样，希望大家熬夜赶工的时候没那么孤单。',
    tags: ['Lo-Fi', '吉他指弹', '学习BGM'],
    categoryIndex: 4,
    duration: 215,
    views: 16800,
  },
  {
    title: '新手拍视频总是发灰发糊？三个机位和布光小技巧立竿见影',
    description: '不需要买很贵的灯，一盏台灯加一块反光板就能把主副光比拉出来。片尾放了调色前后的直出对比。',
    tags: ['摄影入门', '布光技巧', '调色'],
    categoryIndex: 5,
    duration: 446,
    views: 11500,
  },
  {
    title: '从 1080P 到多码率 HLS：视频站到底怎么做到拖动进度条不卡的？',
    description: '以前总好奇拖动进度条的时候播放器在干嘛，后来自己搭了一遍 FFmpeg 切片和 GOP 对齐才彻底明白，用大白话讲给你们听。',
    tags: ['音视频', 'HLS', '技术科普'],
    categoryIndex: 2,
    duration: 604,
    views: 35600,
  },
  {
    title: '年度桌面好物清单：用了一整年真正留下来的 6 件实用装备',
    description: '踩过不少坑之后精简下来的桌面清单，没有恰饭纯主观体验，价格从几十到几百都有。',
    tags: ['好物分享', '数码', '效率工具'],
    categoryIndex: 3,
    duration: 482,
    views: 22400,
  },
  {
    title: '这首插曲一响起我就知道要刀了…盘点那些神级转场配乐名场面',
    description: '整理了最近重温的几部作品里情绪拉满的配乐节点，建议戴上耳机看，第一段鸡皮疙瘩就起来了。',
    tags: ['BGM', '神级转场', '名场面'],
    categoryIndex: 4,
    duration: 337,
    views: 18900,
  },
  {
    title: '一个人全栈开发第 100 天：当弹幕终于飘过屏幕的那一刻',
    description: '从网关、转码到弹幕推送一路踩了不少坑，今天把前端界面也打磨完了，发个视频纪念一下这段日子。',
    tags: ['独立开发', '全栈', '开发日常'],
    categoryIndex: 2,
    duration: 389,
    views: 15300,
  },
  {
    title: '电影感调色不用背参数！搞懂色轮和肤色保护就够用了',
    description: '很多教程一上来就丢 LUT，换个素材直接偏色。其实先把白平衡和对比度曲线拉正，就已经成功一半了。',
    tags: ['达芬奇调色', '后期教程', '电影感'],
    categoryIndex: 5,
    duration: 372,
    views: 9400,
  },
];

const videos = videoSeeds.map((seed, index) => ({
  id: index + 1,
  title: seed.title,
  description: seed.description,
  ownerId: owners[index % owners.length].uid,
  categoryId: categories[seed.categoryIndex].id,
  categoryName: categories[seed.categoryIndex].name,
  tags: seed.tags,
  coverUrl: '',
  duration: seed.duration,
  status: 'PUBLISHED',
  viewCount: seed.views,
  publishedAt: `2026-10-${String((index % 20) + 1).padStart(2, '0')}T10:30:00+08:00`,
  createdAt: `2026-10-${String((index % 20) + 1).padStart(2, '0')}T10:00:00+08:00`,
  updatedAt: `2026-10-${String((index % 20) + 1).padStart(2, '0')}T10:00:00+08:00`,
}));

const liveRooms = [
  { title: '深夜写代码，顺便聊聊重构', notice: '今晚把弹幕合帧和播放器细节顺一遍，有问题直接弹幕问～', cat: 2, online: 342, total: 1840 },
  { title: '周末一起看经典老番，聊聊天', notice: '欢迎新来的小伙伴，弹幕随时互动～', cat: 0, online: 218, total: 1260 },
  { title: '板绘接稿日常：从草图到细化上色', notice: '今天画完这张头像就下播，点歌在弹幕扣歌名', cat: 3, online: 164, total: 920 },
  { title: '深夜吉他点歌台，累了就进来坐会', notice: '轻音乐助眠向，欢迎点歌', cat: 4, online: 96, total: 640 },
].map((room, index) => ({
  roomId: String(5001 + index),
  title: room.title,
  notice: room.notice,
  coverUrl: '',
  ownerId: owners[index % owners.length].uid,
  categoryId: categories[room.cat].id,
  status: 'LIVING',
  onlineCount: room.online,
  viewerTotal: room.total,
  peakOnline: room.online + 120,
  startedAt: '2026-10-26T20:00:00+08:00',
  playUrls: null,
}));

const mockDanmakuSeed = [
  { timeMs: 600, content: '前排打卡！终于等到了', nickname: '晚风吹过麦田', color: '#ffffff', position: 'SCROLL' },
  { timeMs: 1400, content: '这画风和色调也太舒服了吧', nickname: '抹茶芝士球', color: '#ffe169', position: 'SCROLL' },
  { timeMs: 2200, content: '哈哈哈这个表情管理太真实了', nickname: '熬夜冠军小王', color: '#ffffff', position: 'SCROLL' },
  { timeMs: 3100, content: '光影质感拉满，经费在燃烧', nickname: '可乐加冰少糖', color: '#7dd3fc', position: 'TOP' },
  { timeMs: 4000, content: '刚下班点进来，刚好赶上热乎的', nickname: '路口左转见', color: '#ffffff', position: 'SCROLL' },
  { timeMs: 4900, content: '细节拉满，暂停看了三遍', nickname: '白开水加盐', color: '#fb7299', position: 'SCROLL' },
  { timeMs: 5800, content: 'BGM一响瞬间对味了', nickname: '半糖去冰绿茶', color: '#ffffff', position: 'SCROLL' },
  { timeMs: 6700, content: '已三连，UP更新速度再快点哈哈', nickname: '每天想早睡', color: '#86efac', position: 'SCROLL' },
  { timeMs: 7600, content: '这段对话百看不厌', nickname: '周末去吹风', color: '#ffffff', position: 'SCROLL' },
  { timeMs: 8600, content: '来晚了来晚了，还有前排吗', nickname: '橘猫今天吃啥', color: '#ffffff', position: 'SCROLL' },
  { timeMs: 9500, content: '画质真清晰，丝滑不卡顿', nickname: '键盘侠退休了', color: '#7dd3fc', position: 'SCROLL' },
  { timeMs: 10400, content: '下次一定（这次先投个赞）', nickname: '阿哲的小迷弟', color: '#ffe169', position: 'BOTTOM' },
];

const interactionState = new Map<number, { liked: boolean; favorited: boolean; likeCount: number; favoriteCount: number }>();
const followState = new Map<string, { following: boolean; followerCount: number }>();

function page<T>(items: T[], params?: Record<string, unknown>) {
  const pageNo = Number(params?.page ?? 1);
  const pageSize = Number(params?.pageSize ?? 20);
  const start = (pageNo - 1) * pageSize;
  return {
    code: 0,
    message: 'success',
    data: { items: items.slice(start, start + pageSize), total: items.length, page: pageNo, pageSize },
  };
}

function ok(data: unknown) {
  return { code: 0, message: 'success', data };
}

// ---------------------------------------------------------------- 商品 / 订单 mock 数据
const products = [
  ['P20261001001', 'GiliGili 联名陶瓷马克杯', 8900, 3, 1, '上架'],
  ['P20261001002', '橘子汽水帆布托特包', 12900, 2, 1, '上架'],
  ['P20261001003', '高能弹幕贴纸套装', 2900, 1, 1, '上架'],
  ['P20261001004', '深夜写代码加绒卫衣', 19900, 4, 1, '上架'],
  ['P20261001005', '桌面补光灯（便携款）', 15900, 2, 1, '上架'],
  ['P20261001006', '《独立开发实战手记》实体书', 4900, 1, 1, '上架'],
  ['P20261001007', '手绘分镜灵感笔记本', 3900, 2, 1, '上架'],
  ['P20261001008', '桌面悬臂麦克风支架', 7900, 1, 0, '下架'],
] as const;

const mockProducts = products.map(([productId, name, minPrice, skuCount, status, statusName], index) => ({
  id: index + 1,
  productId,
  uid: '1001',
  name,
  description: `${name}，GiliGili 创作者严选周边，支持 7 天无理由退换。`,
  coverUrl: '',
  productType: 1,
  status,
  statusName,
  minPrice,
  skuCount,
}));

interface MockOrderItem {
  id: number;
  productId: string;
  skuId: string;
  productName: string;
  skuName: string;
  unitPrice: number;
  quantity: number;
  totalAmount: number;
}

interface MockOrder {
  id: number;
  orderId: string;
  status: number;
  statusName: string;
  totalAmount: number;
  expireAt: string;
  paidAt: string | null;
  completedAt: string | null;
  cancelledAt: string | null;
  createdAt: string;
  items: MockOrderItem[];
}

const orders: MockOrder[] = [];

function skuOf(productId: string) {
  return {
    skuId: `S${productId.slice(1)}01`,
    name: '默认规格',
    price: mockProducts.find((item) => item.productId === productId)?.minPrice ?? 0,
    status: 1,
    availableStock: 10,
  };
}

function route(
  url: string,
  params?: Record<string, unknown>,
  method = 'GET',
  data?: Record<string, unknown>,
) {
  // ---------------- 认证（mock 模式下任意账号密码都能登录）
  if (url === '/auth/login' || url === '/auth/token/refresh') {
    return ok({
      uid: '1001',
      accessToken: 'mock-access-token',
      refreshToken: '1001.mock-session.secret',
      accessTokenExpiresIn: 1800,
      refreshTokenExpiresIn: 604800,
    });
  }
  if (url === '/auth/logout' || url.startsWith('/auth/register/')) {
    return ok(null);
  }
  if (url === '/auth/verification/send') {
    return ok({ purpose: 'register', type: 'phone', target: 'demo', code: '123456' });
  }
  if (url === '/users/me') {
    return ok({
      uid: '1001',
      nickname: '演示用户',
      avatar: '',
      bio: '这是 mock 模式的演示账号',
      gender: 'unknown',
      role: 'ADMIN',
      followerCount: 12,
      followingCount: 3,
      videoCount: 8,
      createdAt: '2026-09-01T10:00:00+08:00',
    });
  }

  if (url.startsWith('/users/') && (url.endsWith('/relationship') || url.endsWith('/follow'))) {
    const uid = url.split('/')[2] || '1001';
    const current = followState.get(uid) ?? { following: false, followerCount: 1420 };
    if (url.endsWith('/follow')) {
      const next = method === 'POST';
      current.followerCount += next === current.following ? 0 : next ? 1 : -1;
      current.following = next;
    }
    followState.set(uid, current);
    return ok(current);
  }

  if (url.startsWith('/videos/') && url.endsWith('/interactions')) {
    const id = Number(url.split('/')[2]) || 1;
    const state = interactionState.get(id) ?? {
      liked: false,
      favorited: false,
      likeCount: 320 + id * 19,
      favoriteCount: 118 + id * 11,
    };
    interactionState.set(id, state);
    return ok({ videoId: id, ...state });
  }

  if (url.startsWith('/videos/') && (url.endsWith('/like') || url.endsWith('/favorite'))) {
    const parts = url.split('/');
    const id = Number(parts[2]) || 1;
    const isLike = url.endsWith('/like');
    const state = interactionState.get(id) ?? {
      liked: false,
      favorited: false,
      likeCount: 320 + id * 19,
      favoriteCount: 118 + id * 11,
    };
    if (isLike) {
      const nextLiked = method === 'POST' ? !state.liked : false;
      state.likeCount += nextLiked === state.liked ? 0 : nextLiked ? 1 : -1;
      state.liked = nextLiked;
    } else {
      const nextFav = method === 'POST' ? !state.favorited : false;
      state.favoriteCount += nextFav === state.favorited ? 0 : nextFav ? 1 : -1;
      state.favorited = nextFav;
    }
    interactionState.set(id, state);
    return ok({ videoId: id, ...state });
  }

  if (url.startsWith('/danmaku/videos/') && url.endsWith('/history')) {
    const list = mockDanmakuSeed.map((d, idx) => ({
      danmakuId: 8000 + idx,
      clientMsgId: `dm-${idx}`,
      content: d.content,
      uid: String(2000 + idx),
      nickname: d.nickname,
      color: d.color,
      position: d.position,
      timeMs: d.timeMs,
      sentAt: '2026-10-26T20:05:00+08:00',
    }));
    return page(list, params);
  }

  if (url.startsWith('/danmaku/rooms/') && url.endsWith('/history')) {
    const list = mockDanmakuSeed.slice(0, 6).map((d, idx) => ({
      danmakuId: 9000 + idx,
      clientMsgId: `live-dm-${idx}`,
      content: d.content,
      uid: String(2000 + idx),
      nickname: d.nickname,
      color: d.color,
      position: 'SCROLL',
      timeMs: 0,
      sentAt: '2026-10-26T20:05:00+08:00',
    }));
    return page(list, params);
  }

  if (url.startsWith('/videos/') && url.endsWith('/play')) {
    const id = Number(url.split('/')[2]);
    const video = videos.find((item) => item.id === id) ?? videos[0];
    return {
      code: 0,
      message: 'success',
      data: {
        videoId: video.id,
        title: video.title,
        coverUrl: '',
        duration: video.duration,
        format: 'hls',
        // 优先走本地开发的演示 HLS 切片（/__demo-vod/index.m3u8），离线也能直接播放出画面
        playbackUrl: '/__demo-vod/index.m3u8',
        sources: [],
      },
    };
  }

  if (url.startsWith('/videos/')) {
    const id = Number(url.split('/')[2]);
    const video = videos.find((item) => item.id === id);
    return video
      ? { code: 0, message: 'success', data: { ...video, playbackUrl: '', sizeBytes: 0 } }
      : { code: 40401, message: '视频不存在', data: null };
  }

  if (url === '/videos') {
    const keyword = String(params?.keyword ?? '').trim();
    const categoryId = params?.categoryId ? Number(params.categoryId) : undefined;
    const filtered = videos.filter((item) => {
      if (categoryId && item.categoryId !== categoryId) return false;
      if (keyword && !item.title.includes(keyword)) return false;
      return true;
    });
    return page(filtered, params);
  }

  if (url === '/live/rooms') {
    return page(liveRooms, { ...params, pageSize: params?.pageSize ?? 8 });
  }

  if (url.startsWith('/live/rooms/')) {
    const roomId = url.split('/')[3];
    const room = liveRooms.find((item) => item.roomId === roomId) ?? liveRooms[0];
    if (url.endsWith('/play')) {
      return ok({ roomId: room.roomId, status: room.status, playUrls: { hls: '', httpFlv: '' } });
    }
    if (url.endsWith('/online')) {
      return ok({ roomId: room.roomId, onlineCount: room.onlineCount, viewerTotal: room.viewerTotal });
    }
    return ok(room);
  }

  if (url === '/categories') {
    return { code: 0, message: 'success', data: { items: categories } };
  }

  if (url === '/profiles') {
    const uids = String(params?.uids ?? '').split(',').filter(Boolean);
    const items = owners
      .filter((owner) => uids.includes(owner.uid))
      .map((owner) => ({
        ...owner,
        gender: 'unknown',
        followerCount: 1420,
        followingCount: 18,
        videoCount: 12,
        createdAt: '2026-09-01T10:00:00+08:00',
      }));
    return { code: 0, message: 'success', data: { items } };
  }

  // ---------------- 商品
  if (url === '/products') {
    const keyword = String(params?.keyword ?? '').trim();
    const filtered = keyword
      ? mockProducts.filter((item) => item.name.includes(keyword))
      : mockProducts;
    const pageNo = Number(params?.page ?? 1);
    const pageSize = Number(params?.pageSize ?? 12);
    const start = (pageNo - 1) * pageSize;
    return ok({
      items: filtered.slice(start, start + pageSize),
      total: filtered.length,
      page: pageNo,
      pageSize,
    });
  }

  if (url.startsWith('/products/')) {
    const productId = decodeURIComponent(url.split('/')[2]);
    const product = mockProducts.find((item) => item.productId === productId);
    if (!product) return { code: 40410, message: '商品不存在', data: null };
    return ok({
      product,
      skus: [skuOf(product.productId)],
    });
  }

  // ---------------- 订单
  if (url === '/orders' && method === 'GET') {
    const status = params?.status;
    const list = status == null ? orders : orders.filter((item) => item.status === Number(status));
    return ok({ page: 1, size: 10, total: list.length, list });
  }

  if (url === '/orders' && method === 'POST') {
    const items = (data?.items as Array<{ skuId: string; quantity: number }> | undefined) ?? [];
    const orderItems: MockOrderItem[] = items.map((item, index) => {
      const product = mockProducts.find((candidate) => skuOf(candidate.productId).skuId === item.skuId);
      const price = product?.minPrice ?? 0;
      return {
        id: index + 1,
        productId: product?.productId ?? '',
        skuId: item.skuId,
        productName: product?.name ?? '演示商品',
        skuName: '默认规格',
        unitPrice: price,
        quantity: item.quantity,
        totalAmount: price * item.quantity,
      };
    });
    const now = new Date();
    const order: MockOrder = {
      id: orders.length + 1,
      orderId: `O${now.getTime()}`,
      status: 0,
      statusName: '待支付',
      totalAmount: orderItems.reduce((sum, item) => sum + item.totalAmount, 0),
      expireAt: new Date(now.getTime() + 30 * 60_000).toISOString(),
      paidAt: null,
      completedAt: null,
      cancelledAt: null,
      createdAt: now.toISOString(),
      items: orderItems,
    };
    orders.unshift(order);
    return ok(order);
  }

  if (url.startsWith('/orders/')) {
    const orderId = url.split('/')[2];
    const order = orders.find((item) => item.orderId === orderId);
    if (!order) return { code: 40420, message: '订单不存在', data: null };

    if (url.endsWith('/mock-pay')) {
      order.status = 1;
      order.statusName = '已支付';
      order.paidAt = new Date().toISOString();
      return ok(null);
    }
    if (url.endsWith('/cancel')) {
      order.status = 3;
      order.statusName = '已取消';
      order.cancelledAt = new Date().toISOString();
      return ok(order);
    }
    return ok(order);
  }

  return { code: 40401, message: `未 mock 的接口: ${url}`, data: null };
}
