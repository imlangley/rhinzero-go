import assert from 'node:assert/strict';
import { test } from 'node:test';
import { bytes, dayName, initials, siteName, span, took, when } from './format.ts';

test('times follow WIB, not the device', () => {
  const now = Date.UTC(2026, 11, 25, 18, 0); // 01.00 WIB on the 26th
  assert.equal(when(Date.UTC(2026, 11, 25, 17, 5), now), '00.05');
  assert.match(when(Date.UTC(2026, 11, 25, 16, 55), now), /^25 Des 23\.55$/);
  assert.equal(when(Date.UTC(2025, 0, 2), now), '2 Jan 2025');
  assert.equal(when(0, now), '');
});

test('sizes and durations pick one readable unit', () => {
  assert.equal(span(59_400), '59 detik');
  assert.equal(span(3 * 86_400_000 + 5), '3 hari');
  assert.equal(took(420), '420 md');
  assert.equal(took(2_340), '2,3 dtk');
  assert.equal(bytes(999), '999 B');
  assert.equal(bytes(1536), '1,5 KB');
  assert.equal(bytes(3.8 * 1024 ** 3), '3,8 GB');
});

test('chat days and avatar letters', () => {
  const now = Date.UTC(2026, 11, 25, 18, 0); // 01.00 WIB on the 26th
  assert.equal(dayName(Date.UTC(2026, 11, 25, 17, 5), now), 'Hari ini');
  assert.equal(dayName(Date.UTC(2026, 11, 25, 16, 55), now), 'Kemarin');
  assert.equal(dayName(Date.UTC(2026, 11, 24, 10), now), '24 Desember 2026');
  assert.equal(initials('Dewi Lestari Ayu'), 'DL');
  assert.equal(initials('🔥 sari'), 'S');
  assert.equal(initials('🔥'), '');
});

test('site names', () => {
  assert.deepEqual(['tiktok', 'youtube', 'instagram', 'x'].map(siteName), ['TikTok', 'YouTube', 'Instagram', 'X']);
});
