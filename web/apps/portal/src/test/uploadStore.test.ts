import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { StorageLike } from '../lib/sessions.ts';
import type { VideoAsset } from '../lib/types.ts';
import {
  UPLOADED_VIDEOS_KEY,
  readUploadedVideos,
  reconcileUploadedVideos,
  upsertUploadedVideo,
} from '../utils/uploadStore.ts';
import type { UploadedVideoRecord } from '../utils/uploadStore.ts';

function createMemoryStorage(): StorageLike {
  const store = new Map<string, string>();
  return {
    getItem(key: string): string | null {
      return store.get(key) ?? null;
    },
    setItem(key: string, value: string): void {
      store.set(key, value);
    },
    removeItem(key: string): void {
      store.delete(key);
    },
  };
}

function makeLocalRecord(overrides: Partial<UploadedVideoRecord> & { videoId: string }): UploadedVideoRecord {
  return {
    title: 'Local Video',
    filename: 'video.mp4',
    sizeBytes: 1024,
    sha256: 'abc123',
    drmEnabled: false,
    hevcEnabled: true,
    workflowId: '',
    status: 'transcoding',
    createdAtUnix: 1700000000,
    ...overrides,
  };
}

function makeBackendAsset(overrides: Partial<VideoAsset> & { videoId: string }): VideoAsset {
  return {
    ownerUid: 'guest',
    title: 'Backend Video',
    description: '',
    status: 'ready',
    auditStatus: 'approved',
    durationMs: 60000,
    coverUrl: '',
    spriteUrl: '',
    dashManifestPath: '',
    hlsManifestPath: '',
    drmEnabled: false,
    watermarkSeed: '',
    profiles: [],
    createdAtUnix: 1700000000,
    ...overrides,
  };
}

test('reconcileUploadedVideos prunes ghost localStorage records absent from complete backend list', () => {
  const storage = createMemoryStorage();
  upsertUploadedVideo(
    makeLocalRecord({ videoId: 'vid_ghost_1', title: 'EP02 ghost', status: 'transcoding' }),
    storage,
  );
  upsertUploadedVideo(
    makeLocalRecord({ videoId: 'vid_live_1', title: 'EP03 old title', status: 'transcoding', drmEnabled: false }),
    storage,
  );

  const reconciled = reconcileUploadedVideos(
    [
      makeBackendAsset({
        videoId: 'vid_live_1',
        title: 'EP03 synced',
        status: 'ready',
        drmEnabled: true,
      }),
    ],
    { isCompleteList: true, storage },
  );

  assert.equal(reconciled.length, 1);
  assert.equal(reconciled[0]?.videoId, 'vid_live_1');
  assert.equal(reconciled[0]?.title, 'EP03 synced');
  assert.equal(reconciled[0]?.status, 'ready');
  assert.equal(reconciled[0]?.drmEnabled, true);

  // Persisted to storage so ghost record does not reappear on reload.
  const persisted = readUploadedVideos(storage);
  assert.equal(persisted.length, 1);
  assert.equal(persisted[0]?.videoId, 'vid_live_1');
  assert.ok(storage.getItem(UPLOADED_VIDEOS_KEY));
});

test('reconcileUploadedVideos preserves active uploading video even before backend list catches up', () => {
  const storage = createMemoryStorage();
  upsertUploadedVideo(
    makeLocalRecord({ videoId: 'vid_active', title: 'Uploading now', status: 'uploading' }),
    storage,
  );
  upsertUploadedVideo(
    makeLocalRecord({ videoId: 'vid_deleted', title: 'Deleted ghost', status: 'transcoding' }),
    storage,
  );

  const reconciled = reconcileUploadedVideos([], {
    preserveVideoId: 'vid_active',
    isCompleteList: true,
    storage,
  });

  assert.equal(reconciled.length, 1);
  assert.equal(reconciled[0]?.videoId, 'vid_active');
  assert.equal(reconciled[0]?.status, 'uploading');
});

test('reconcileUploadedVideos does not prune missing items when backend list is paginated/partial', () => {
  const storage = createMemoryStorage();
  upsertUploadedVideo(
    makeLocalRecord({ videoId: 'vid_page2', title: 'Older video on page 2', status: 'ready' }),
    storage,
  );

  const reconciled = reconcileUploadedVideos(
    [makeBackendAsset({ videoId: 'vid_page1', status: 'ready' })],
    { isCompleteList: false, storage },
  );

  assert.equal(reconciled.length, 1);
  assert.equal(reconciled[0]?.videoId, 'vid_page2');
});
