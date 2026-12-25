// Fails the build when the panel outgrows its budget or came out empty.
import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { gzipSync } from 'node:zlib';

const dist = new URL('../../internal/panel/dist/', import.meta.url);
writeFileSync(new URL('.gitkeep', dist), '');
const budget = { js: 120 * 1024, css: 25 * 1024 };
const total = { js: 0, css: 0 };
for (const name of readdirSync(new URL('assets/', dist))) {
  const kind = name.split('.').pop();
  if (kind in total) total[kind] += gzipSync(readFileSync(new URL('assets/' + name, dist))).length;
}
if (!readFileSync(new URL('index.html', dist), 'utf8').includes('/assets/')) throw new Error('index.html has no built assets');
for (const [kind, size] of Object.entries(total)) {
  console.log(`${kind}: ${(size / 1024).toFixed(1)} KB gzip of ${budget[kind] / 1024} KB`);
  if (size === 0 || size > budget[kind]) throw new Error(`${kind} is empty or over budget`);
}
