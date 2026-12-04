#!/usr/bin/env node
// Resident Sharp/libvips encoder for the static-still comparison harness.
//
// Started once by internal/media/ffmpeg/encoder_compare_test.go and kept warm.
// Protocol: one JSON object per line on stdin, one JSON object per line on
// stdout. Only "sharp" is imported, via createRequire from ENCODER_V1_ROOT's
// package.json; no v1 config/.env/runtime modules and no sockets are touched.
//
// Request:  {"id":N,"op":"encode","input":"<base64>",
//            "options":{"lossless":bool,"quality":0..100,"resize":0|side}}
// Response: {"id":N,"ok":true,"output":"<base64>","inner_ms":X,"bytes":B}
//           {"id":N,"ok":false,"error":"..."}
//
// inner_ms measures only the .webp().toBuffer() call (engine time), so Node
// startup, IPC and base64 framing are not confused with encode cost.

import { createRequire } from "node:module";
import path from "node:path";
import { performance } from "node:perf_hooks";

const MAX_INPUT = 16 * 1024 * 1024;
const MAX_OUTPUT = 16 * 1024 * 1024;
const MAX_LINE = 48 * 1024 * 1024;
const DEFAULT_QUALITY = 80;
const EFFORT = 4; // libwebp method, explicit so lossy and lossless match

function inputTooLarge(n) {
  return n > MAX_INPUT;
}

function parseRequest(line) {
  let req;
  try {
    req = JSON.parse(line);
  } catch {
    throw new Error("request is not valid JSON");
  }
  if (typeof req !== "object" || req === null) throw new Error("request must be an object");
  if (!Number.isInteger(req.id)) throw new Error("request.id must be an integer");
  if (req.op !== "encode") throw new Error(`unsupported op: ${req.op}`);
  if (typeof req.input !== "string" || req.input.length === 0) {
    throw new Error("request.input (base64) is required");
  }
  const o = req.options || {};
  const lossless = o.lossless === true;
  const quality = o.quality === undefined ? DEFAULT_QUALITY : o.quality;
  if (!lossless && (!Number.isFinite(quality) || quality < 0 || quality > 100)) {
    throw new Error("quality must be 0..100");
  }
  const resize = o.resize === undefined ? 0 : o.resize;
  if (resize !== 0 && (!Number.isInteger(resize) || resize < 1 || resize > 4096)) {
    throw new Error("resize must be 0 or 1..4096");
  }
  return { id: req.id, input: req.input, lossless, quality, resize };
}

function webpOptions(req) {
  return req.lossless
    ? { lossless: true, effort: EFFORT }
    : { quality: req.quality, effort: EFFORT };
}

function decodeInput(b64) {
  const buf = Buffer.from(b64, "base64");
  if (buf.length === 0) throw new Error("decoded input is empty");
  if (inputTooLarge(buf.length)) {
    throw new Error(`input ${buf.length} bytes exceeds ${MAX_INPUT}`);
  }
  return buf;
}

async function encodeWith(sharp, req) {
  const input = decodeInput(req.input);
  let img = sharp(input);
  if (req.resize) img = img.resize(req.resize, req.resize, { fit: "fill" });
  const started = performance.now();
  const out = await img.webp(webpOptions(req)).toBuffer();
  const inner = performance.now() - started;
  if (out.length > MAX_OUTPUT) {
    throw new Error(`output ${out.length} bytes exceeds ${MAX_OUTPUT}`);
  }
  return { out, inner };
}

// Bounded newline reader: caps a single protocol line and tolerates CRLF.
async function* readLines(stream, maxLine) {
  let parts = [];
  let len = 0;
  for await (const chunk of stream) {
    let start = 0;
    let idx;
    while ((idx = chunk.indexOf(0x0a, start)) >= 0) {
      parts.push(chunk.subarray(start, idx));
      len += idx - start;
      let line = Buffer.concat(parts, len);
      parts = [];
      len = 0;
      if (line.length && line[line.length - 1] === 0x0d) line = line.subarray(0, line.length - 1);
      yield line.toString("utf8");
      start = idx + 1;
    }
    if (start < chunk.length) {
      parts.push(chunk.subarray(start));
      len += chunk.length - start;
    }
    if (len > maxLine) throw new Error(`protocol line exceeds ${maxLine} bytes`);
  }
  if (len > 0) {
    let line = Buffer.concat(parts, len);
    if (line.length && line[line.length - 1] === 0x0d) line = line.subarray(0, line.length - 1);
    yield line.toString("utf8");
  }
}

function selfTest() {
  const eq = (name, cond) => {
    if (!cond) throw new Error(`self-test failed: ${name}`);
  };
  const good = parseRequest(
    JSON.stringify({
      id: 1,
      op: "encode",
      input: Buffer.from("x").toString("base64"),
      options: { quality: 80, resize: 512 },
    }),
  );
  eq("id", good.id === 1);
  eq("quality", good.quality === 80);
  eq("resize", good.resize === 512);
  eq("lossless-off", good.lossless === false);
  eq("webp-lossy", webpOptions(good).quality === 80 && webpOptions(good).effort === EFFORT);

  const lossless = parseRequest(
    JSON.stringify({ id: 2, op: "encode", input: "AA==", options: { lossless: true } }),
  );
  eq("webp-lossless", webpOptions(lossless).lossless === true);

  let threw = false;
  try {
    parseRequest("nope");
  } catch {
    threw = true;
  }
  eq("bad-json", threw);

  threw = false;
  try {
    parseRequest(JSON.stringify({ id: 1, op: "encode" }));
  } catch {
    threw = true;
  }
  eq("missing-input", threw);

  eq("input-cap-ok", inputTooLarge(MAX_INPUT) === false);
  eq("input-cap-over", inputTooLarge(MAX_INPUT + 1) === true);

  threw = false;
  try {
    decodeInput("");
  } catch {
    threw = true;
  }
  eq("empty-input", threw);

  process.stdout.write(JSON.stringify({ self_test: true, ok: true }) + "\n");
}

async function main() {
  const args = process.argv.slice(2);
  if (args.includes("--self-test")) {
    selfTest();
    return;
  }

  const v1Root = process.env.ENCODER_V1_ROOT || "/opt/rhinzero";
  const require = createRequire(path.join(v1Root, "package.json"));
  let sharp;
  try {
    sharp = require("sharp");
  } catch (e) {
    process.stderr.write(`cannot require sharp from ${v1Root}: ${e?.message || e}\n`);
    process.exit(1);
  }
  // Single-image comparison: no cross-request cache, one worker thread.
  sharp.cache(false);
  sharp.concurrency(1);

  const versions = sharp.versions || {};
  process.stdout.write(
    JSON.stringify({
      ready: true,
      sharp_version: versions.sharp || "",
      vips_version: versions.vips || "",
      runtime: process.version,
    }) + "\n",
  );

  for await (const line of readLines(process.stdin, MAX_LINE)) {
    if (!line.trim()) continue;
    let id = null;
    try {
      const req = parseRequest(line);
      id = req.id;
      const { out, inner } = await encodeWith(sharp, req);
      process.stdout.write(
        JSON.stringify({
          id,
          ok: true,
          output: out.toString("base64"),
          inner_ms: Number(inner.toFixed(3)),
          bytes: out.length,
        }) + "\n",
      );
    } catch (e) {
      process.stdout.write(JSON.stringify({ id, ok: false, error: e?.message || String(e) }) + "\n");
    }
  }
}

main().catch((e) => {
  process.stderr.write(`fatal: ${e?.stack || e}\n`);
  process.exit(1);
});
