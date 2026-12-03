#!/usr/bin/env node
// Benchmarks the REAL v1 Node.js sticker/audio pipeline on shared fixtures.
// Imports only toolkit/media/{exif,ffmpeg,ffmpegRuntime}.js from the v1 root;
// never index.js, config, .env, WA or anything that opens a socket.

import { promises as fsp } from "node:fs";
import os from "node:os";
import path from "node:path";
import { performance } from "node:perf_hooks";
import { pathToFileURL } from "node:url";

const META = { packname: "『 R 』", author: "『 R 』" };
const STATIC_FIXTURES = [
  "static-photo.jpg",
  "static-detail.png",
  "static-flat.png",
  "static-text.png",
  "static-alpha.png",
];
const VIDEO_FIXTURES = [
  "video-moderate.mp4",
  "video-hard.mp4",
  "video-smooth.mp4",
  "video-short.mp4",
  "video-audio.mp4",
];
// v1 has no dedicated audio fixture in the shared set; the audio-bearing video
// is the only source for the opus/waveform scenarios.
const SOUND_FIXTURE = "video-audio.mp4";

// 1x1 transparent PNG, used only to warm sharp/node-webpmux imports (unrecorded).
const WARM_PNG = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
  "base64",
);

function die(message) {
  console.error(`fatal: ${message}`);
  process.exit(2);
}

function parseArgs(argv) {
  const args = { runs: 2, only: "all" };
  for (let i = 0; i < argv.length; i += 1) {
    const key = argv[i];
    const take = () => {
      const value = argv[i + 1];
      if (value === undefined || value.startsWith("--")) die(`missing value for ${key}`);
      i += 1;
      return value;
    };
    switch (key) {
      case "--fixtures":
        args.fixtures = take();
        break;
      case "--out":
        args.out = take();
        break;
      case "--v1":
        args.v1 = take();
        break;
      case "--runs": {
        const n = Number(take());
        if (!Number.isInteger(n) || n < 1) die("--runs must be a positive integer");
        args.runs = n;
        break;
      }
      case "--only": {
        const value = take();
        if (!["static", "animated", "sound"].includes(value)) {
          die("--only must be one of static|animated|sound");
        }
        args.only = value;
        break;
      }
      default:
        die(`unknown argument: ${key}`);
    }
  }
  for (const required of ["fixtures", "out", "v1"]) {
    if (!args[required]) die(`--${required} is required`);
  }
  return args;
}

async function exists(p) {
  try {
    await fsp.access(p);
    return true;
  } catch {
    return false;
  }
}

async function readV1Head(root) {
  try {
    const head = (await fsp.readFile(path.join(root, ".git", "HEAD"), "utf8")).trim();
    if (!head.startsWith("ref: ")) return head;
    const ref = head.slice(5).trim();
    try {
      return (await fsp.readFile(path.join(root, ".git", ref), "utf8")).trim();
    } catch {
      return "";
    }
  } catch {
    return "";
  }
}

async function readSharpVersion(v1Root) {
  try {
    const raw = await fsp.readFile(
      path.join(v1Root, "node_modules", "sharp", "package.json"),
      "utf8",
    );
    return JSON.parse(raw).version || "";
  } catch {
    return "";
  }
}

async function importModule(filePath, label) {
  if (!(await exists(filePath))) die(`v1 ${label} not found at ${filePath}`);
  try {
    return await import(pathToFileURL(filePath).href);
  } catch (error) {
    die(`cannot import v1 ${label} (${filePath}): ${error?.message || error}`);
  }
}

function requireFns(mod, names, label) {
  for (const name of names) {
    if (typeof mod[name] !== "function") die(`v1 ${label} is missing export ${name}()`);
  }
}

function round(ms) {
  return Number(ms.toFixed(3));
}

// writeExifImg/writeExifVid return a temp file path in current v1; tolerate a
// Buffer if that ever changes. Returns bytes and removes the temp file.
async function consumeResult(result, destPath) {
  const bytes = Buffer.isBuffer(result) ? result : await fsp.readFile(result);
  await fsp.writeFile(destPath, bytes);
  return bytes.length;
}

async function discardResult(result) {
  if (typeof result === "string") {
    try {
      await fsp.unlink(result);
    } catch {
      // best-effort temp cleanup
    }
  }
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  const v1Root = path.resolve(args.v1);
  const fixturesDir = path.resolve(args.fixtures);
  const outDir = path.resolve(args.out);

  // v1 prefers the ffmpeg-static package path even when its binary was not
  // downloaded; force the same system ffmpeg the Go harness uses so both
  // pipelines run on one binary. Must happen before importing v1 modules.
  if (!process.env.FFMPEG_BINARY) process.env.FFMPEG_BINARY = "ffmpeg";
  if (!process.env.FFPROBE_BINARY) process.env.FFPROBE_BINARY = "ffprobe";

  if (!(await exists(v1Root))) die(`v1 root does not exist: ${v1Root}`);
  await fsp.mkdir(path.join(outDir, "v1"), { recursive: true });

  if (!(await exists(fixturesDir))) {
    console.error(`warning: fixtures dir not found: ${fixturesDir} (all scenarios will be skipped)`);
  }

  const exif = await importModule(path.join(v1Root, "toolkit", "media", "exif.js"), "exif.js");
  const ff = await importModule(path.join(v1Root, "toolkit", "media", "ffmpeg.js"), "ffmpeg.js");
  const runtime = await importModule(
    path.join(v1Root, "toolkit", "media", "ffmpegRuntime.js"),
    "ffmpegRuntime.js",
  );

  requireFns(exif, ["writeExifImg", "writeExifVid"], "exif.js");
  requireFns(ff, ["convertToOpus", "generateWaveform"], "ffmpeg.js");

  const nodeVersion = process.version;
  const v1Head = await readV1Head(v1Root);
  const sharpVersion = await readSharpVersion(v1Root);
  const host = os.hostname();
  const jsonlPath = path.join(outDir, "node-v1.jsonl");
  await fsp.writeFile(jsonlPath, "");

  const selected = {
    static: args.only === "all" || args.only === "static",
    animated: args.only === "all" || args.only === "animated",
    sound: args.only === "all" || args.only === "sound",
  };

  // Warm lazy imports (sharp is imported inside exif.js on first static call)
  // so run 1 is not skewed by module load. Unrecorded, no fixture consumed.
  if (selected.static) {
    try {
      await discardResult(await exif.writeExifImg(WARM_PNG, META, false, {}));
    } catch {
      // Real runs will surface the failure in their rows.
    }
  }

  const base = {
    host,
    runtime: "node",
    v1_head: v1Head,
    node_version: nodeVersion,
    sharp_version: sharpVersion,
  };
  const runs = args.runs;

  const emit = async (row) => {
    await fsp.appendFile(jsonlPath, `${JSON.stringify(row)}\n`);
  };

  const emitSkipped = async (scenario, fixture, pipeline, reason) => {
    await emit({
      ...base,
      scenario,
      fixture,
      pipeline,
      runs,
      ok: false,
      skipped: true,
      error: reason,
    });
  };

  if (selected.static) {
    for (const fixture of STATIC_FIXTURES) {
      const src = path.join(fixturesDir, fixture);
      if (!(await exists(src))) {
        await emitSkipped("sticker-static", fixture, "v1-exif-img", "fixture missing");
        continue;
      }
      for (let run = 0; run < runs; run += 1) {
        const row = {
          ...base,
          scenario: "sticker-static",
          fixture,
          pipeline: "v1-exif-img",
          bytes: 0,
          time_ms: 0,
          runs,
          ok: false,
        };
        let result;
        try {
          const input = await fsp.readFile(src);
          const started = performance.now();
          result = await exif.writeExifImg(input, META, false, {});
          const elapsed = performance.now() - started;
          const dest = path.join(outDir, "v1", `${fixture}.webp`);
          row.bytes = await consumeResult(result, dest);
          row.time_ms = round(elapsed);
          row.ok = true;
          row.output_path = dest;
        } catch (error) {
          row.error = error?.message || String(error);
        } finally {
          await discardResult(result);
        }
        await emit(row);
      }
    }
  }

  if (selected.animated) {
    for (const fixture of VIDEO_FIXTURES) {
      const src = path.join(fixturesDir, fixture);
      if (!(await exists(src))) {
        await emitSkipped("sticker-animated", fixture, "v1-exif-vid", "fixture missing");
        continue;
      }
      for (let run = 0; run < runs; run += 1) {
        const row = {
          ...base,
          scenario: "sticker-animated",
          fixture,
          pipeline: "v1-exif-vid",
          bytes: 0,
          time_ms: 0,
          runs,
          ok: false,
        };
        let result;
        try {
          const input = await fsp.readFile(src);
          const started = performance.now();
          result = await exif.writeExifVid(input, META, false, { durationSeconds: 10 });
          const elapsed = performance.now() - started;
          const dest = path.join(outDir, "v1", `${fixture}.webp`);
          row.bytes = await consumeResult(result, dest);
          row.time_ms = round(elapsed);
          row.ok = true;
          row.output_path = dest;
        } catch (error) {
          row.error = error?.message || String(error);
        } finally {
          await discardResult(result);
        }
        await emit(row);
      }
    }
  }

  if (selected.sound) {
    const src = path.join(fixturesDir, SOUND_FIXTURE);
    const missing = !(await exists(src));
    if (missing) {
      await emitSkipped("sound-opus", SOUND_FIXTURE, "v1-opus-48k", "fixture missing");
      await emitSkipped("sound-waveform", SOUND_FIXTURE, "v1-waveform", "fixture missing");
    } else {
      for (let run = 0; run < runs; run += 1) {
        const opusRow = {
          ...base,
          scenario: "sound-opus",
          fixture: SOUND_FIXTURE,
          pipeline: "v1-opus-48k",
          bytes: 0,
          time_ms: 0,
          runs,
          ok: false,
        };
        const waveRow = {
          ...base,
          scenario: "sound-waveform",
          fixture: SOUND_FIXTURE,
          pipeline: "v1-waveform",
          bytes: 0,
          time_ms: 0,
          runs,
          ok: false,
        };
        let opus;
        try {
          const input = await fsp.readFile(src);
          const started = performance.now();
          opus = await ff.convertToOpus(input, { maxSeconds: 10 });
          const elapsed = performance.now() - started;
          const dest = path.join(outDir, "v1", `${SOUND_FIXTURE}.opus`);
          await fsp.writeFile(dest, opus);
          opusRow.bytes = opus.length;
          opusRow.time_ms = round(elapsed);
          opusRow.ok = true;
          opusRow.output_path = dest;
        } catch (error) {
          const message = error?.message || String(error);
          opusRow.error = message;
          waveRow.error = `upstream opus failed: ${message}`;
        }

        if (opusRow.ok) {
          try {
            const started = performance.now();
            const waveform = await ff.generateWaveform(opus);
            const elapsed = performance.now() - started;
            waveRow.bytes = Buffer.from(waveform, "base64").length;
            waveRow.waveform_length = waveform.length;
            waveRow.time_ms = round(elapsed);
            waveRow.ok = true;
          } catch (error) {
            waveRow.error = error?.message || String(error);
          }
        }

        await emit(opusRow);
        await emit(waveRow);
        opus = null;
      }
    }
  }

  let ffmpegBinary = "";
  let ffprobeBinary = "";
  try {
    ffmpegBinary = runtime.resolveFfmpegBinary() || "";
    ffprobeBinary = runtime.resolveFfprobeBinary() || "";
  } catch {
    // path resolution only; never spawn ffmpeg here
  }

  const cpus = os.cpus();
  const meta = {
    runtime: "node",
    node_version: nodeVersion,
    platform: process.platform,
    arch: process.arch,
    host,
    cpu_model: cpus[0]?.model || "",
    cpu_count: cpus.length,
    total_mem_bytes: os.totalmem(),
    v1_root: v1Root,
    v1_head: v1Head,
    sharp_version: sharpVersion,
    ffmpeg_binary: ffmpegBinary,
    ffprobe_binary: ffprobeBinary,
    ladder: exif.VIDEO_WEBP_LADDER ?? null,
    ladder_note: exif.VIDEO_WEBP_LADDER
      ? "from v1 exif.js export"
      : "v1 exif.js does not export VIDEO_WEBP_LADDER",
    runs,
    only: args.only,
  };
  await fsp.writeFile(path.join(outDir, "node-meta.json"), `${JSON.stringify(meta, null, 2)}\n`);
}

main().catch((error) => {
  console.error(`fatal: ${error?.stack || error}`);
  process.exit(1);
});
