import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  LIVE_ABR_DOWNGRADE_BUFFER_SEC,
  LIVE_ABR_DOWNGRADE_RATIO,
  LIVE_ABR_MIN_UPGRADE_BUFFER_SEC,
  LIVE_ABR_UPGRADE_HYSTERESIS_RATIO,
  LIVE_ABR_UPGRADE_STABLE_FRAGMENTS,
  LiveAbrHysteresisController,
} from '../utils/liveAbrPolicy.ts';

const LEVELS = [
  { bitrate: 500_000 },
  { bitrate: 1_500_000 },
  { bitrate: 3_000_000 },
  { bitrate: 6_000_000 },
];

function makeController(): LiveAbrHysteresisController {
  const controller = new LiveAbrHysteresisController();
  controller.setLevels(LEVELS);
  controller.setAutoEnabled(true);
  return controller;
}

test('conservative ABR constants match the live policy contract', () => {
  assert.equal(LIVE_ABR_UPGRADE_STABLE_FRAGMENTS, 3);
  assert.equal(LIVE_ABR_UPGRADE_HYSTERESIS_RATIO, 1.35);
  assert.equal(LIVE_ABR_DOWNGRADE_RATIO, 0.95);
  assert.equal(LIVE_ABR_MIN_UPGRADE_BUFFER_SEC, 2.0);
  assert.equal(LIVE_ABR_DOWNGRADE_BUFFER_SEC, 1.2);
});

test('low measured bandwidth downgrades immediately to the highest affordable lower rung', () => {
  const controller = makeController();
  assert.equal(controller.getCappedMaxLevel(), 3);
  assert.equal(controller.getStableUpgradeCount(), 0);

  // 1 Mbps cannot sustain 6 Mbps; among lower rungs only 500 kbps fits.
  const decision = controller.evaluateFragment({
    currentLevel: 3,
    bandwidthBps: 1_000_000,
    forwardBufferSec: 5,
  });
  assert.equal(decision.action, 'downgrade');
  assert.equal(decision.cappedMaxLevel, 0);
  assert.equal(decision.targetLevel, 0);
  assert.equal(controller.getCappedMaxLevel(), 0);
  assert.equal(controller.getStableUpgradeCount(), 0);
});

test('bandwidth just below 0.95x current bitrate still downgrades immediately', () => {
  const controller = makeController();
  const decision = controller.evaluateFragment({
    currentLevel: 3,
    bandwidthBps: 5_699_999,
    forwardBufferSec: 8,
  });
  assert.equal(decision.action, 'downgrade');
  // Highest rung below 6 Mbps that 5.699999 Mbps can carry is 3 Mbps (idx 2).
  assert.equal(decision.cappedMaxLevel, 2);
  assert.equal(decision.targetLevel, 2);
});

test('low forward buffer downgrades one rung immediately even with ample bandwidth', () => {
  const controller = makeController();
  const decision = controller.evaluateFragment({
    currentLevel: 3,
    bandwidthBps: 20_000_000,
    forwardBufferSec: 0.8,
  });
  assert.equal(decision.action, 'downgrade');
  assert.equal(decision.cappedMaxLevel, 2);
  assert.equal(decision.targetLevel, 2);
  assert.equal(controller.getStableUpgradeCount(), 0);
});

test('upgrade waits for 3 consecutive stable fragments and only moves one rung', () => {
  const controller = makeController();
  const ample = {
    currentLevel: 0,
    bandwidthBps: 20_000_000,
    forwardBufferSec: 4,
  };
  const first = controller.evaluateFragment(ample);
  assert.equal(first.action, 'hold');
  assert.equal(first.cappedMaxLevel, 0);
  assert.equal(controller.getStableUpgradeCount(), 1);

  const second = controller.evaluateFragment(ample);
  assert.equal(second.action, 'hold');
  assert.equal(second.cappedMaxLevel, 0);
  assert.equal(controller.getStableUpgradeCount(), 2);

  const third = controller.evaluateFragment(ample);
  assert.equal(third.action, 'upgrade');
  assert.equal(third.cappedMaxLevel, 1);
  assert.equal(third.targetLevel, 1);
  assert.equal(controller.getStableUpgradeCount(), 0);
  assert.equal(controller.getCappedMaxLevel(), 1);
});

test('hysteresis dead-zone resets the stable counter and holds the current level', () => {
  const controller = makeController();
  // current 1.5 Mbps, next 3 Mbps -> upgrade requires >= 4.05 Mbps.
  const high = {
    currentLevel: 1,
    bandwidthBps: 4_100_000,
    forwardBufferSec: 4,
  };
  assert.equal(controller.evaluateFragment(high).action, 'hold');
  assert.equal(controller.evaluateFragment(high).action, 'hold');
  assert.equal(controller.getStableUpgradeCount(), 2);

  // Dead-zone [0.95 * cur, 1.35 * next) = [1.425 Mbps, 4.05 Mbps).
  const deadzone = controller.evaluateFragment({
    currentLevel: 1,
    bandwidthBps: 3_000_000,
    forwardBufferSec: 4,
  });
  assert.equal(deadzone.action, 'hold');
  assert.equal(deadzone.cappedMaxLevel, 1);
  assert.equal(controller.getStableUpgradeCount(), 0);
});

test('upgrade threshold uses 1.35x next bitrate and 2.0s buffer exactly', () => {
  const controller = makeController();
  // Next level is 1.5 Mbps -> threshold 2.025 Mbps.
  const justBelow = controller.evaluateFragment({
    currentLevel: 0,
    bandwidthBps: 2_025_000 - 1,
    forwardBufferSec: 3,
  });
  assert.equal(justBelow.action, 'hold');
  assert.equal(controller.getStableUpgradeCount(), 0);

  const lowBuffer = controller.evaluateFragment({
    currentLevel: 0,
    bandwidthBps: 2_025_000,
    forwardBufferSec: 1.9,
  });
  assert.equal(lowBuffer.action, 'hold');
  assert.equal(controller.getStableUpgradeCount(), 0);

  for (let index = 0; index < 2; index += 1) {
    const hold = controller.evaluateFragment({
      currentLevel: 0,
      bandwidthBps: 2_025_000,
      forwardBufferSec: 2.0,
    });
    assert.equal(hold.action, 'hold');
  }
  const upgrade = controller.evaluateFragment({
    currentLevel: 0,
    bandwidthBps: 2_025_000,
    forwardBufferSec: 2.0,
  });
  assert.equal(upgrade.action, 'upgrade');
  assert.equal(upgrade.targetLevel, 1);
  assert.equal(upgrade.cappedMaxLevel, 1);
});

test('after a downgrade, stable fragments release only one level at a time', () => {
  const controller = makeController();
  const down = controller.evaluateFragment({
    currentLevel: 3,
    bandwidthBps: 600_000,
    forwardBufferSec: 4,
  });
  assert.equal(down.action, 'downgrade');
  assert.equal(down.cappedMaxLevel, 0);

  const stable = {
    currentLevel: 0,
    bandwidthBps: 20_000_000,
    forwardBufferSec: 5,
  };
  assert.equal(controller.evaluateFragment(stable).action, 'hold');
  assert.equal(controller.evaluateFragment(stable).action, 'hold');
  const released = controller.evaluateFragment(stable);
  assert.equal(released.action, 'upgrade');
  assert.equal(released.targetLevel, 1);
  assert.equal(released.cappedMaxLevel, 1);
});

test('lowest rung stays capped at 0 without emitting a downgrade', () => {
  const controller = makeController();
  const decision = controller.evaluateFragment({
    currentLevel: 0,
    bandwidthBps: 100_000,
    forwardBufferSec: 0.5,
  });
  assert.equal(decision.action, 'hold');
  assert.equal(decision.cappedMaxLevel, 0);
  assert.equal(controller.getStableUpgradeCount(), 0);
});

test('manual mode disables evaluation and keeps the cap unchanged', () => {
  const controller = makeController();
  controller.setAutoEnabled(false);
  const decision = controller.evaluateFragment({
    currentLevel: 3,
    bandwidthBps: 100_000,
    forwardBufferSec: 0.1,
  });
  assert.equal(decision.action, 'hold');
  assert.equal(decision.cappedMaxLevel, 3);
  assert.equal(controller.getStableUpgradeCount(), 0);

  controller.setAutoEnabled(true);
  controller.reset();
  assert.equal(controller.getCappedMaxLevel(), 3);
  assert.equal(controller.getStableUpgradeCount(), 0);
});

test('levels are normalized by bitrate even when supplied out of order', () => {
  const controller = new LiveAbrHysteresisController();
  controller.setLevels([
    { bitrate: 6_000_000 },
    { bitrate: 500_000 },
    { bitrate: 3_000_000 },
  ]);
  const decision = controller.evaluateFragment({
    currentLevel: 0, // 6 Mbps
    bandwidthBps: 1_000_000,
    forwardBufferSec: 4,
  });
  assert.equal(decision.action, 'downgrade');
  // Highest affordable rung is 500 kbps (original index 1).
  assert.equal(decision.cappedMaxLevel, 1);
  assert.equal(decision.targetLevel, 1);
});
