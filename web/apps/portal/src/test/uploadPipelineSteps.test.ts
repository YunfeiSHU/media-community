import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  TRANSCODING_STATUS_HINT,
  buildUploadPipelineSteps,
  statusToPipelinePercent,
} from '../utils/uploadPipelineSteps.ts';

test('buildUploadPipelineSteps switches step 3 title by DRM flag', () => {
  const drmSteps = buildUploadPipelineSteps(true);
  assert.equal(drmSteps.length, 4);
  assert.equal(drmSteps[2]?.id, 3);
  assert.equal(drmSteps[2]?.title, 'Shaka CBCS 加密切片与上传');
  assert.equal(drmSteps[0]?.title, '分片直传 MinIO');
  assert.equal(drmSteps[1]?.title, 'FFmpeg 多码率转码');
  assert.equal(drmSteps[3]?.title, '内容安全审核与上架');

  const nonDrmSteps = buildUploadPipelineSteps(false);
  assert.equal(nonDrmSteps[2]?.title, 'Shaka CMAF 双清单切片与上传');
});

test('buildUploadPipelineSteps partitions 0..100 without gaps', () => {
  for (const enableDrm of [true, false]) {
    const steps = buildUploadPipelineSteps(enableDrm);
    assert.equal(steps[0]?.start, 0);
    assert.equal(steps[steps.length - 1]?.end, 100);
    for (let i = 0; i < steps.length; i += 1) {
      assert.ok(steps[i]!.end > steps[i]!.start);
      if (i > 0) {
        assert.equal(steps[i]!.start, steps[i - 1]!.end);
      }
    }
  }
});

test('statusToPipelinePercent maps backend statuses without faking step 2 completion', () => {
  assert.equal(statusToPipelinePercent('uploading'), 20);
  assert.equal(statusToPipelinePercent('transcoding'), 50);
  assert.notEqual(statusToPipelinePercent('transcoding'), 65);
  assert.equal(statusToPipelinePercent('auditing'), 88);
  assert.equal(statusToPipelinePercent('ready'), 100);
  assert.equal(statusToPipelinePercent('failed'), 100);
  assert.equal(statusToPipelinePercent('blocked'), 100);
  assert.equal(statusToPipelinePercent('unknown'), 35);

  // While transcoding (50%) the active step is step 2 and step 3 is pending.
  const steps = buildUploadPipelineSteps(true);
  const transcodingPercent = statusToPipelinePercent('transcoding');
  const active = steps.find(
    (step) => transcodingPercent >= step.start && transcodingPercent < step.end,
  );
  assert.equal(active?.id, 2);
});

test('transcoding status hint mentions transcode, packaging and no duplicate submit', () => {
  assert.match(TRANSCODING_STATUS_HINT, /转码/);
  assert.match(TRANSCODING_STATUS_HINT, /切片/);
  assert.match(TRANSCODING_STATUS_HINT, /上传/);
  assert.match(TRANSCODING_STATUS_HINT, /请勿重复点击提交/);
});
