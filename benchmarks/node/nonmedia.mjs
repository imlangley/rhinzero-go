#!/usr/bin/env node
// Non-media v1 comparison harness.
//
// This script imports ONLY the allowlisted, already-reviewed pure modules below
// from the v1 checkout. It never touches the bot entry point, config, .env,
// cookies, sessions, SQLite, WhatsApp, providers, or any network path. The
// allowlist is deliberate: services/games/* and the listed toolkit helpers do
// not boot the bot.
//
// Fast functions are measured with a bounded warmup and an adaptive batch. The
// recorded time_ms is the batch mean per operation, not a percentile, not a
// live command latency, and not a claim about provider/WhatsApp performance.

import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { promises as fsp } from "node:fs";
import os from "node:os";
import path from "node:path";
import { performance } from "node:perf_hooks";
import { pathToFileURL } from "node:url";
import { syncBuiltinESMExports } from "node:module";

import http from "node:http";
import https from "node:https";
import net from "node:net";
import tls from "node:tls";
import dns from "node:dns";

const REQUIRED_ROW_FIELDS = ["scenario", "fixture", "pipeline", "run", "time_ms", "bytes", "runtime", "ok", "error"];

const GAME_HTML = {
  tetris: { key: "tetris", exportName: "tetrisHtml" },
  "2048": { key: "2048", local: "g2048", exportName: "g2048Html" },
  ular: { key: "ular", local: "snake", exportName: "snakeHtml" },
  tictactoe: { key: "tictactoe", exportName: "tictactoeHtml" },
  catur: { key: "catur", local: "chess", exportName: "chessHtml" },
  mario: { key: "mario", exportName: "marioHtml" },
};

const MODULE_SPECS = [
  { key: "gameCatalog", rel: "services/games/gameCatalog.js", reason: "pure catalog lookup + HTML template lookup; its only imports are HTML string modules" },
  { key: "checklists", rel: "services/personal/checklists.js", reason: "parser/validator are pure; persistence functions are not called" },
  { key: "reminders", rel: "services/personal/reminders.js", reason: "parser/validator are pure; persistence functions are not called" },
  { key: "personalShared", rel: "services/personal/shared.js", reason: "uses node:crypto randomUUID only, no I/O or config" },
  { key: "toolCallDedupe", rel: "services/ai/toolCallDedupe.js", reason: "pure normalization + in-memory dedupe state; imports safeJson only" },
  { key: "safeJson", rel: "toolkit/utils/safeJson.js", reason: "pure parse/fallback helper, no I/O" },
  { key: "timeContext", rel: "services/ai/timeContext.js", reason: "Intl/Date formatting only, no I/O" },
  { key: "aiRuntimeCommands", rel: "services/ai/aiRuntimeCommands.js", reason: "frozen declaration tables only" },
  { key: "aiToolRegistry", rel: "services/ai/aiToolRegistry.js", reason: "pure declarations/eligibility; imports only the two AI declaration modules" },
  { key: "aiCommandPolicy", rel: "services/ai/aiCommandPolicy.js", reason: "frozen command sets only" },
  { key: "actionMemory", rel: "toolkit/ai/actionMemory.js", reason: "pure normalization/TTL/ring helpers; fake memory passed by this harness" },
  { key: "downloaderFormatting", rel: "helpers/Events/downloader/formatting.js", reason: "pure formatting helpers; imports only toolkit/downloaders/shared.js" },
  { key: "downloaderShared", rel: "toolkit/downloaders/shared.js", reason: "pure byte/queue formatting helpers, no I/O" },
  { key: "sqliteClient", rel: "toolkit/db/sqliteClient.js", reason: "REAL v1 SqliteDocumentStore source; instantiated only with explicit synthetic dbPath; defaultDbPath is never called" },
  { key: "nodeSqlite", rel: "connection/nodeSqlite.js", reason: "REAL v1 node:sqlite driver adapter; imports only node:sqlite" },
  { key: "instancePaths", rel: "toolkit/instancePaths.js", reason: "REAL v1 path helpers imported by sqliteClient; appDataPath/ensureInstanceData are never called" },
];

const GAME_HTML_SPECS = [
  { key: "gameHtmlChess", rel: "services/games/html/chess.js", exportName: "chessHtml" },
  { key: "gameHtmlG2048", rel: "services/games/html/g2048.js", exportName: "g2048Html" },
  { key: "gameHtmlMario", rel: "services/games/html/mario.js", exportName: "marioHtml" },
  { key: "gameHtmlSnake", rel: "services/games/html/snake.js", exportName: "snakeHtml" },
  { key: "gameHtmlTetris", rel: "services/games/html/tetris.js", exportName: "tetrisHtml" },
  { key: "gameHtmlTictactoe", rel: "services/games/html/tictactoe.js", exportName: "tictactoeHtml" },
];

const REQUIRED_EXPORTS = {
  gameCatalog: ["GAMES", "listGameNames", "resolveGame", "buildGameHtml"],
  checklists: ["PERSONAL_CHECKLISTS_COLLECTION", "parseChecklistAddArgs", "validateChecklistInput", "createChecklist", "listActiveChecklists", "markChecklistItemDone", "archiveChecklist"],
  reminders: ["PERSONAL_REMINDERS_COLLECTION", "parseReminderAddArgs", "validateReminderInput", "createReminder", "listPendingReminders", "markReminderDone", "cancelReminder", "getDueReminders", "claimReminderForSending", "markReminderSent", "releaseReminderAfterSendFailure"],
  personalShared: ["createPublicId"],
  toolCallDedupe: ["normalizeToolCallArgs", "createToolCallDedupeState", "shouldBlockDuplicateToolCall"],
  safeJson: ["safeJsonParse"],
  timeContext: ["DEFAULT_TIMEZONE", "getCurrentTimeParts", "formatCurrentTime", "buildCurrentTimeContext", "executeCurrentTimeTool"],
  aiRuntimeCommands: ["AI_RUNTIME_TOOLS", "AI_SAFE_RUNTIME_COMMANDS"],
  aiToolRegistry: ["IMAGE_QUERY_PLANNER_GUIDANCE", "AI_TOOL_CONTEXT_REGISTRY", "getEligibleToolCategories", "buildAiAgentCommands", "normalizeAiCommand", "getAiCommandNames", "isAiCommandAllowed", "getAiCommandDenyMessage"],
  aiCommandPolicy: ["GROUP_ADMIN_COMMANDS", "GROUP_ADMIN_ONLY_COMMANDS", "GROUP_MANAGER_COMMANDS", "GROUP_MUTATION_COMMANDS", "MODEL_DRIVEN_SAFE_COMMANDS", "PUBLIC_AI_COMMANDS"],
  actionMemory: ["getRecentBotActions", "appendBotAction", "formatBotActionsForPrompt", "ACTION_MEMORY_KEY"],
  downloaderFormatting: ["transformErrorMessage", "maxDownloaderBytes", "ytDlpMode", "isUrlInput", "formatCount", "formatDuration", "formatUploadDate", "formatGallerySize", "normalizeDeliveryMetadata", "buildCaption", "buildGalleryCaption", "apiPayloadToResolvedMedia", "firstString", "normalizeTikTokMediaItems", "normalizeTikTokAudioUrl", "formatShortCount", "normalizeApiMediaItems"],
  downloaderShared: ["formatBytes", "queueSaturation", "createQueueMonitor"],
  sqliteClient: ["SqliteDocumentStore", "defaultDbPath"],
  nodeSqlite: ["createNodeSqliteConnection"],
  instancePaths: ["resolveInstancePaths", "appDataPath", "ensureInstanceData"],
  gameHtmlChess: ["chessHtml"],
  gameHtmlG2048: ["g2048Html"],
  gameHtmlMario: ["marioHtml"],
  gameHtmlSnake: ["snakeHtml"],
  gameHtmlTetris: ["tetrisHtml"],
  gameHtmlTictactoe: ["tictactoeHtml"],
};

// Personal persistence is now measured with the real SqliteDocumentStore in an
// isolated staged database. If the source hash or node:sqlite import fails the
// affected scenarios emit concrete blocked rows through module status instead.
const BLOCKED_SCENARIOS = [];

const NETWORK_STATE = { installed: false, partial: [], attempts: [] };
const NETWORK_RESTORE = [];

function die(message) {
  console.error(`fatal: ${message}`);
  process.exit(2);
}

async function exists(filePath) {
  try {
    await fsp.access(filePath);
    return true;
  } catch {
    return false;
  }
}

function sha256Hex(value) {
  return createHash("sha256").update(value).digest("hex");
}

function canonicalize(value) {
  if (value instanceof Date) return { $date: value.toISOString() };
  if (value instanceof Set) return { $set: [...value].map((item) => canonicalize(item)) };
  if (value instanceof Map) return { $map: [...value.entries()].map(([key, item]) => [canonicalize(key), canonicalize(item)]) };
  if (Buffer.isBuffer(value)) return { $buffer: value.toString("base64"), $bytes: value.length };
  if (Array.isArray(value)) return value.map((item) => canonicalize(item));
  if (value && typeof value === "object") {
    const out = {};
    for (const key of Object.keys(value).sort()) out[key] = canonicalize(value[key]);
    return out;
  }
  return value;
}

function stableStringify(value) {
  return JSON.stringify(canonicalize(value));
}

function outputText(value) {
  if (typeof value === "string") return value;
  if (value === undefined) return "undefined";
  return stableStringify(value);
}

function outputBytes(value) {
  return Buffer.byteLength(outputText(value), "utf8");
}

function outputSha(value) {
  return sha256Hex(outputText(value));
}

function round(value, digits = 6) {
  const factor = 10 ** digits;
  return Math.round(value * factor) / factor;
}

function decodeSource(raw, rel) {
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(raw);
  } catch (error) {
    throw new Error(`${rel} is not valid UTF-8: ${error?.message || error}`);
  }
}

function assertSourceShape(raw, spec) {
  const text = decodeSource(raw, spec.rel);
  if (spec.rel === "services/games/gameCatalog.js") {
    assert.ok(text.includes("export function buildGameHtml"));
    assert.ok(text.includes("export function resolveGame"));
  }
  if (spec.rel.includes("/html/")) {
    assert.ok(text.includes(`export const ${spec.exportName}`));
  }
  if (spec.rel === "toolkit/db/sqliteClient.js") {
    assert.ok(text.includes("class SqliteDocumentStore"));
    assert.ok(text.includes("export { SqliteDocumentStore, defaultDbPath }"));
    assert.ok(text.includes("createScopedLogger"));
  }
  if (spec.rel === "connection/nodeSqlite.js") {
    assert.ok(text.includes('from "node:sqlite"'));
    assert.ok(text.includes("export function createNodeSqliteConnection"));
  }
  if (spec.rel === "toolkit/instancePaths.js") {
    assert.ok(text.includes("export const appDataPath"));
    assert.ok(text.includes("export function ensureInstanceData"));
  }
  return text;
}

function trap(label) {
  return () => {
    NETWORK_STATE.attempts.push(label);
    throw new Error(`benchmark network blocked: ${label}`);
  };
}

function installNetworkGuard() {
  if (NETWORK_STATE.installed) return;
  const targets = [
    [globalThis, "fetch", "fetch"],
    [http, "request", "http.request"],
    [http, "get", "http.get"],
    [https, "request", "https.request"],
    [https, "get", "https.get"],
    [net, "connect", "net.connect"],
    [net, "createConnection", "net.createConnection"],
    [net.Socket.prototype, "connect", "Socket.connect"],
    [tls, "connect", "tls.connect"],
    [dns, "lookup", "dns.lookup"],
    [dns, "resolve", "dns.resolve"],
    [dns, "resolve4", "dns.resolve4"],
    [dns, "resolve6", "dns.resolve6"],
  ];
  for (const [owner, name, label] of targets) {
    try {
      const original = owner[name];
      if (typeof original !== "function") continue;
      owner[name] = trap(label);
      NETWORK_RESTORE.push(() => { owner[name] = original; });
    } catch (error) {
      NETWORK_STATE.partial.push(`${label}: ${error?.message || error}`);
    }
  }
  if (dns?.promises) {
    for (const name of ["lookup", "resolve", "resolve4", "resolve6"]) {
      try {
        const original = dns.promises[name];
        if (typeof original !== "function") continue;
        dns.promises[name] = trap(`dns.promises.${name}`);
        NETWORK_RESTORE.push(() => { dns.promises[name] = original; });
      } catch (error) {
        NETWORK_STATE.partial.push(`dns.promises.${name}: ${error?.message || error}`);
      }
    }
  }
  syncBuiltinESMExports();
  NETWORK_STATE.installed = true;
}

function restoreNetworkGuard() {
  while (NETWORK_RESTORE.length) {
    try { NETWORK_RESTORE.pop()(); } catch {}
  }
  syncBuiltinESMExports();
  NETWORK_STATE.installed = false;
}

function parseArgs(argv) {
  const args = {
    runs: 3,
    only: "all",
    selfTest: false,
    warmupMs: 30,
    maxWarmupIterations: 2048,
    batchMs: 20,
    maxBatch: 4096,
  };
  for (let i = 0; i < argv.length; i += 1) {
    const key = argv[i];
    const take = () => {
      const value = argv[i + 1];
      if (value === undefined || value.startsWith("--")) die(`missing value for ${key}`);
      i += 1;
      return value;
    };
    if (key === "--v1") args.v1 = take();
    else if (key === "--out") args.out = take();
    else if (key === "--reviewed-hashes") args.reviewedHashes = take();
    else if (key === "--only") args.only = take();
    else if (key === "--self-test") args.selfTest = true;
    else if (key === "--runs" || key === "--runs3") {
      const raw = key === "--runs3" ? "3" : take();
      const value = Number(raw);
      if (!Number.isInteger(value) || value < 3) die("--runs must be an integer >= 3 (repeat each measurement at least 3 times)");
      args.runs = value;
    } else if (key.startsWith("--runs=")) {
      const value = Number(key.slice("--runs=".length));
      if (!Number.isInteger(value) || value < 3) die("--runs must be an integer >= 3 (repeat each measurement at least 3 times)");
      args.runs = value;
    } else if (key === "--warmup-ms") args.warmupMs = Math.max(1, Number(take()));
    else if (key === "--max-warmup") args.maxWarmupIterations = Math.max(1, Number(take()));
    else if (key === "--batch-ms") args.batchMs = Math.max(1, Number(take()));
    else if (key === "--max-batch") args.maxBatch = Math.max(1, Number(take()));
    else if (key === "--help" || key === "-h") {
      console.log("usage: node benchmarks/node/nonmedia.mjs --v1 <v1-root> --out <isolated-results> --runs 3 --reviewed-hashes <manifest.json> [--only <substr|comma,list>] [--self-test]");
      process.exit(0);
    } else {
      die(`unknown argument: ${key}`);
    }
  }
  return args;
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

async function hashFiles(root, specs) {
  const out = [];
  for (const spec of specs) {
    const abs = path.join(root, spec.rel);
    try {
      const raw = await fsp.readFile(abs);
      out.push({ path: spec.rel, sha256: sha256Hex(raw), bytes: raw.length, available: true });
    } catch (error) {
      out.push({ path: spec.rel, sha256: "", bytes: 0, available: false, error: error?.message || String(error) });
    }
  }
  return out;
}

// The manifest is produced by the parent from the inspected read-only sibling,
// never from unreviewed VPS files. Schema: {modules: [{path, sha256}]}.
async function readReviewedHashes(filePath) {
  if (!filePath) return { hashes: new Map(), error: "--reviewed-hashes manifest absent; no v1 import is authorized" };
  try {
    const raw = await fsp.readFile(filePath, "utf8");
    if (Buffer.byteLength(raw) > 65536) throw new Error("manifest exceeds 64 KiB");
    const manifest = JSON.parse(raw);
    assert.ok(Array.isArray(manifest.modules), "manifest.modules must be an array");
    const allowed = new Set(MODULE_SPECS.concat(GAME_HTML_SPECS).map((spec) => spec.rel));
    const hashes = new Map();
    for (const item of manifest.modules) {
      assert.ok(allowed.has(item.path), `unreviewed manifest path: ${item.path}`);
      assert.match(item.sha256, /^[a-f0-9]{64}$/);
      assert.ok(!hashes.has(item.path), `duplicate manifest path: ${item.path}`);
      hashes.set(item.path, item.sha256);
    }
    return { hashes, error: "" };
  } catch (error) {
    return { hashes: new Map(), error: `reviewed manifest rejected: ${error?.message || error}` };
  }
}

async function loadModules(root, stageDir, reviewed) {
  const mods = {};
  const status = {};
  const before = [];
  const all = MODULE_SPECS.concat(GAME_HTML_SPECS);
  for (const spec of all) {
    try {
      const raw = await fsp.readFile(path.join(root, spec.rel));
      const hash = sha256Hex(raw);
      const expected = reviewed.hashes.get(spec.rel);
      before.push({ path: spec.rel, sha256: hash, expected_sha256: expected || "", bytes: raw.length, available: true });
      if (reviewed.error || !expected || hash !== expected) {
        status[spec.key] = reviewed.error || (!expected ? `reviewed hash absent: ${spec.rel}` : `reviewed hash mismatch: ${spec.rel}`);
        continue;
      }
      assertSourceShape(raw, spec);
      const dest = path.join(stageDir, "source", spec.rel);
      await fsp.mkdir(path.dirname(dest), { recursive: true });
      await fsp.writeFile(dest, raw, { flag: "wx" });
      status[spec.key] = "";
    } catch (error) {
      if (!before.some((item) => item.path === spec.rel)) {
        before.push({ path: spec.rel, sha256: "", bytes: 0, available: false, error: error?.message || String(error) });
      }
      status[spec.key] = `source unavailable: ${spec.rel}: ${error?.message || error}`;
    }
  }
  const dependencies = {
    gameCatalog: GAME_HTML_SPECS.map((spec) => spec.key),
    checklists: ["personalShared"], reminders: ["personalShared"],
    toolCallDedupe: ["safeJson"],
    aiToolRegistry: ["aiRuntimeCommands", "aiCommandPolicy"],
    downloaderFormatting: ["downloaderShared"],
    sqliteClient: ["nodeSqlite", "instancePaths"],
  };
  // All dependencies here are leaf modules, so one pass closes this graph.
  for (const [key, deps] of Object.entries(dependencies)) {
    const blocked = deps.filter((dep) => status[dep]);
    if (!status[key] && blocked.length) status[key] = `dependency blocked: ${blocked.map((dep) => `${dep}: ${status[dep]}`).join("; ")}`;
  }
  await fsp.mkdir(path.join(stageDir, "source"), { recursive: true });
  await fsp.writeFile(path.join(stageDir, "source", "package.json"), '{"type":"module"}\n', { flag: "wx" });
  // Logger boundary stub only: the REAL sqliteClient source imports this bare
  // alias. No real logger source, env, fs logging, or panel state is imported.
  const loggerDir = path.join(stageDir, "source", "node_modules", "@rhinzero", "observability");
  await fsp.mkdir(loggerDir, { recursive: true });
  await fsp.writeFile(path.join(loggerDir, "package.json"), '{"name":"@rhinzero/observability","type":"module","private":true}\n', { flag: "wx" });
  await fsp.writeFile(path.join(loggerDir, "panelLogger.js"), [
    "const noop = () => {};",
    "export function createScopedLogger() {",
    "  return { info: noop, warn: noop, error: noop, debug: noop, trace: noop };",
    "}",
    "export default { createScopedLogger };",
    "",
  ].join("\n"), { flag: "wx" });
  for (const spec of all) {
    if (status[spec.key]) continue;
    try {
      const mod = await import(pathToFileURL(path.join(stageDir, "source", spec.rel)).href);
      const missing = (REQUIRED_EXPORTS[spec.key] || []).filter((name) => !(name in mod));
      if (missing.length) throw new Error(`missing export(s): ${missing.join(", ")}`);
      if (spec.exportName) assert.equal(typeof mod[spec.exportName], "string");
      mods[spec.key] = mod;
    } catch (error) {
      status[spec.key] = `import failed: ${error?.message || error}`;
    }
  }
  return { mods, status, before };
}

function assertOutSafe(v1Root, outDir) {
  const rel = path.relative(v1Root, outDir);
  if (rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel))) {
    die("--out must be outside the v1 root; refusing to write into the v1 checkout");
  }
}

function makeFakeMemory(seed = []) {
  const data = new Map();
  for (const [scope, key, value] of seed) data.set(`${scope}\u0000${key}`, value);
  return {
    getItem(scope, key) { return data.get(`${scope}\u0000${key}`); },
    setItem(scope, key, value) { data.set(`${scope}\u0000${key}`, value); },
    raw(scope, key) { return data.get(`${scope}\u0000${key}`); },
  };
}

function makeScenario(def) {
  const fixtureValue = def.fixtureValue === undefined ? def.fixture : def.fixtureValue;
  const fixtureText = typeof fixtureValue === "string" ? fixtureValue : stableStringify(fixtureValue);
  return {
    scenario: def.scenario,
    fixture: def.fixture,
    pipeline: def.pipeline,
    requires: def.requires || [],
    fixtureValue,
    fixtureBytes: Buffer.byteLength(fixtureText, "utf8"),
    fixtureSha256: sha256Hex(fixtureText),
    setup: def.setup || (() => ({})),
    reset: def.reset || null,
    fn: def.fn,
    assertFn: def.assertFn,
    note: def.note || "",
    targetBatchMs: def.targetBatchMs,
    maxBatch: def.maxBatch,
    opCount: Number.isInteger(def.opCount) && def.opCount > 0 ? def.opCount : 1,
  };
}

function buildScenarios(mods) {
  const scenarios = [];
  const add = (def) => scenarios.push(makeScenario(def));
  const games = mods.gameCatalog;
  // Object.keys enumerates the integer-like key "2048" before the string keys;
  // this is the actual reviewed v1 GAMES enumeration order, not Go slice order.
  const expectedCatalog = [
    ["2048", "2048", "g2048", "gabung ubin sampai 2048"],
    ["tetris", "Tetris", "tetris", "klasik 10x20, swipe + d-pad"],
    ["ular", "Ular", "snake", "snake klasik"],
    ["tictactoe", "Tic Tac Toe", "tictactoe", "vs AI minimax / 2P lokal"],
    ["catur", "Catur", "chess", "vs AI negamax / pass-and-play"],
    ["mario", "Mario Run", "mario", "retro platformer, tap to jump"],
  ];
  const assertGameShape = () => {
    assert.deepEqual(games.listGameNames(), expectedCatalog.map(([name]) => name));
    assert.deepEqual(Object.keys(games.GAMES), expectedCatalog.map(([name]) => name));
    for (const [name, title, local, note] of expectedCatalog) {
      const entry = games.GAMES[name];
      assert.equal(entry.title, title);
      assert.equal(entry.local, local);
      assert.equal(entry.note, note);
      assert.equal(entry.cdn, null);
      assert.equal(entry.multiplayer, false);
    }
    assert.equal(games.GAMES["2048"].local, "g2048");
  };

  // ── games/gameCatalog.js ────────────────────────────────────────────────
  add({
    scenario: "games-catalog",
    fixture: "catalog",
    pipeline: "v1-listGameNames",
    requires: ["gameCatalog"],
    fixtureValue: "catalog:v1",
    fn: () => games.listGameNames(),
    assertFn: (out) => {
      assert.deepEqual([...out].sort(), ["2048", "catur", "mario", "tetris", "tictactoe", "ular"].sort());
      assertGameShape();
    },
  });

  add({
    scenario: "games-declaration",
    fixture: "immutable-catalog",
    pipeline: "v1-GAMES-shape",
    requires: ["gameCatalog"],
    fixtureValue: { games: expectedCatalog.map(([name]) => name) },
    fn: () => {
      const names = games.listGameNames();
      const attempts = [];
      // Only the catalog object is frozen in v1; do not assume entry objects are.
      try { games.GAMES.injected = { title: "x" }; } catch (error) { attempts.push(error?.message || String(error)); }
      return { frozen: Object.isFrozen(games.GAMES), attempts, titles: names.map((name) => games.GAMES[name].title) };
    },
    assertFn: (out) => {
      assert.equal(out.frozen, true);
      assert.equal(out.attempts.length, 1);
      assert.deepEqual(out.titles, expectedCatalog.map(([, title]) => title));
      assertGameShape();
    },
  });

  add({
    scenario: "game-resolve",
    fixture: "aliases",
    pipeline: "v1-resolveGame",
    requires: ["gameCatalog"],
    opCount: 9,
    fixtureValue: { inputs: ["ttt", "tictac", "snake", "chess", "run", "platformer", "TETRIS", " 2048 ", "nope"] },
    fn: () => {
      const inputs = ["ttt", "tictac", "snake", "chess", "run", "platformer", "TETRIS", " 2048 ", "nope"];
      return inputs.map((input) => ({ input, name: games.resolveGame(input)?.name ?? null }));
    },
    assertFn: (out) => {
      assert.deepEqual(out, [
        { input: "ttt", name: "tictactoe" },
        { input: "tictac", name: "tictactoe" },
        { input: "snake", name: "ular" },
        { input: "chess", name: "catur" },
        { input: "run", name: "mario" },
        { input: "platformer", name: "mario" },
        { input: "TETRIS", name: "tetris" },
        { input: " 2048 ", name: "2048" },
        { input: "nope", name: null },
      ]);
    },
  });

  for (const [name, info] of Object.entries(GAME_HTML)) {
    const expectedKey = info.local === "g2048" ? "gameHtmlG2048" : info.local === "snake" ? "gameHtmlSnake" : info.local === "chess" ? "gameHtmlChess" : `gameHtml${name[0].toUpperCase()}${name.slice(1)}`;
    add({
      scenario: "game-html",
      fixture: name,
      pipeline: "v1-buildGameHtml",
      requires: ["gameCatalog", expectedKey],
      fixtureValue: name,
      fn: () => games.buildGameHtml(name),
      assertFn: (out) => {
        const expectedRaw = mods[expectedKey]?.[info.exportName];
        const expectedBytes = Buffer.from(expectedRaw, "utf8");
        const expectedText = decodeSource(expectedBytes, info.local || name);
        assert.equal(typeof out, "string");
        assert.ok(out.startsWith("<!DOCTYPE html>"));
        assert.ok(out.length > 1000);
        assert.ok(out.includes("<title>"));
        assert.ok(!out.includes("GAME_WS"));
        assert.ok(!out.includes("GAME_PID"));
        assert.ok(!out.includes("WebSocket"));
        assert.equal(out, expectedText);
        assert.equal(Buffer.byteLength(out, "utf8"), expectedBytes.length);
        assert.equal(sha256Hex(out), sha256Hex(expectedBytes));
      },
      note: "v1 template literal must equal buildGameHtml output byte-for-byte; meta keeps its SHA-256 for Go HTML comparison",
    });
  }

  // ── services/personal/{checklists,reminders,shared}.js ──────────────────
  const checklists = mods.checklists;
  add({
    scenario: "checklist-parse",
    fixture: "valid-basic",
    pipeline: "v1-parseChecklistAddArgs",
    requires: ["checklists"],
    fixtureValue: "add Belanja|beras, telur\nsusu",
    fn: () => checklists.parseChecklistAddArgs("add Belanja|beras, telur\nsusu"),
    assertFn: (out) => assert.deepEqual(out, { ok: true, value: { title: "Belanja", items: ["beras", "telur", "susu"] } }),
  });
  add({
    scenario: "checklist-parse",
    fixture: "invalid-no-pipe",
    pipeline: "v1-parseChecklistAddArgs",
    requires: ["checklists"],
    fixtureValue: "add Belanja beras",
    fn: () => checklists.parseChecklistAddArgs("add Belanja beras"),
    assertFn: (out) => assert.deepEqual(out, { ok: false, error: "formatnya: .checklist add Judul|item 1, item 2" }),
  });
  add({
    scenario: "checklist-validate",
    fixture: "valid-basic",
    pipeline: "v1-validateChecklistInput",
    requires: ["checklists"],
    fixtureValue: { title: "Belanja", items: ["beras", "telur"] },
    fn: () => checklists.validateChecklistInput({ title: "Belanja", items: ["beras", "telur"] }),
    assertFn: (out) => assert.deepEqual(out, { ok: true, value: { title: "Belanja", items: ["beras", "telur"] } }),
  });
  add({
    scenario: "checklist-validate",
    fixture: "invalid-matrix",
    pipeline: "v1-validateChecklistInput",
    requires: ["checklists"],
    opCount: 4,
    fixtureValue: { cases: ["empty-title", "empty-items", "too-many", "item-too-long"] },
    fn: () => [
      checklists.validateChecklistInput({ title: "", items: ["beras"] }),
      checklists.validateChecklistInput({ title: "Belanja", items: [] }),
      checklists.validateChecklistInput({ title: "Belanja", items: Array.from({ length: 51 }, (_, index) => `item ${index}`) }),
      checklists.validateChecklistInput({ title: "Belanja", items: ["x".repeat(201)] }),
    ],
    assertFn: (out) => assert.deepEqual(out.map((item) => item.error), [
      "judul checklist kosong.",
      "item checklist kosong.",
      "maksimal 50 item per checklist.",
      "ada item checklist yang kepanjangan.",
    ]),
  });

  const reminders = mods.reminders;
  const parseReminder = (text, duration) => reminders.parseReminderAddArgs(text, { now: 1000, parseTimeString: () => duration });
  add({
    scenario: "reminder-parse",
    fixture: "valid-basic",
    pipeline: "v1-parseReminderAddArgs",
    requires: ["reminders"],
    fixtureValue: { args: "add 10 menit|minum obat", now: 1000, durationMs: 600000 },
    fn: () => parseReminder("add 10 menit|minum obat", 600000),
    assertFn: (out) => assert.deepEqual(out, { ok: true, value: { text: "minum obat", dueAt: new Date(601000), durationMs: 600000 } }),
  });
  add({
    scenario: "reminder-parse",
    fixture: "invalid-no-pipe",
    pipeline: "v1-parseReminderAddArgs",
    requires: ["reminders"],
    fixtureValue: { args: "add 10 menit minum", now: 1000, durationMs: 600000 },
    fn: () => parseReminder("add 10 menit minum", 600000),
    assertFn: (out) => assert.deepEqual(out, { ok: false, error: "formatnya: .remind add 10 menit|minum obat" }),
  });
  add({
    scenario: "reminder-parse",
    fixture: "invalid-duration",
    pipeline: "v1-parseReminderAddArgs",
    requires: ["reminders"],
    fixtureValue: { args: "add nanti|minum", now: 1000, durationMs: NaN },
    fn: () => parseReminder("add nanti|minum", NaN),
    assertFn: (out) => assert.deepEqual(out, { ok: false, error: "durasi reminder ga kebaca. contoh: 10 menit, 2 jam, 1 hari" }),
  });
  add({
    scenario: "reminder-validate",
    fixture: "valid-basic",
    pipeline: "v1-validateReminderInput",
    requires: ["reminders"],
    fixtureValue: { text: "x", offsetMs: 30000 },
    fn: () => {
      const now = Date.parse("2026-01-01T00:00:00.000Z");
      return reminders.validateReminderInput({ text: "x", dueAt: new Date(now + 30000) }, { now });
    },
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.value.text, "x");
      assert.ok(out.value.dueAt instanceof Date);
    },
  });
  add({
    scenario: "reminder-validate",
    fixture: "invalid-matrix",
    pipeline: "v1-validateReminderInput",
    requires: ["reminders"],
    opCount: 3,
    fixtureValue: { cases: ["empty", "too-soon", "too-far"], now: "2026-01-01T00:00:00.000Z" },
    fn: () => {
      const now = Date.parse("2026-01-01T00:00:00.000Z");
      return [
        reminders.validateReminderInput({ text: "", dueAt: new Date(now + 30000) }, { now }),
        reminders.validateReminderInput({ text: "x", dueAt: new Date(now + 29999) }, { now }),
        reminders.validateReminderInput({ text: "x", dueAt: new Date(now + 366 * 24 * 60 * 60 * 1000) }, { now }),
      ];
    },
    assertFn: (out) => assert.deepEqual(out.map((item) => item.error), [
      "isi reminder kosong.",
      "minimal reminder 30 detik dari sekarang.",
      "maksimal reminder 365 hari dari sekarang.",
    ]),
  });

  const personalShared = mods.personalShared;
  add({
    scenario: "personal-shared",
    fixture: "public-id",
    pipeline: "v1-createPublicId",
    requires: ["personalShared"],
    fixtureValue: { prefix: "chk" },
    fn: () => personalShared.createPublicId("chk"),
    assertFn: (out) => assert.match(out, /^chk_[a-f0-9]{8}$/),
  });

  // ── services/ai/toolCallDedupe.js + toolkit/utils/safeJson.js ───────────
  const safeJson = mods.safeJson;
  add({
    scenario: "safejson-parse",
    fixture: "valid-object",
    pipeline: "v1-safeJsonParse",
    requires: ["safeJson"],
    fixtureValue: '{"display_text":"Open","url":"https://example.com"}',
    fn: () => safeJson.safeJsonParse('{"display_text":"Open","url":"https://example.com"}', { fallback: null }),
    assertFn: (out) => assert.deepEqual(out, { display_text: "Open", url: "https://example.com" }),
  });
  add({
    scenario: "safejson-parse",
    fixture: "invalid-fallback",
    pipeline: "v1-safeJsonParse",
    requires: ["safeJson"],
    fixtureValue: "[",
    fn: () => {
      const errors = [];
      const value = safeJson.safeJsonParse("[", { fallback: [], onError: (error) => errors.push(error.message) });
      return { value, errors };
    },
    assertFn: (out) => {
      assert.deepEqual(out.value, []);
      assert.equal(out.errors.length, 1);
      assert.ok(out.errors[0].length > 0);
    },
  });
  add({
    scenario: "safejson-parse",
    fixture: "oversized-fallback",
    pipeline: "v1-safeJsonParse",
    requires: ["safeJson"],
    fixtureValue: { input: '{"a":1}', maxBytes: 4 },
    fn: () => {
      const errors = [];
      const value = safeJson.safeJsonParse('{"a":1}', { fallback: null, maxBytes: 4, onError: (error) => errors.push(error.message) });
      return { value, errors };
    },
    assertFn: (out) => {
      assert.equal(out.value, null);
      assert.deepEqual(out.errors, ["safeJsonParse input exceeds maxBytes"]);
    },
  });
  add({
    scenario: "safejson-parse",
    fixture: "non-string-fallback",
    pipeline: "v1-safeJsonParse",
    requires: ["safeJson"],
    fixtureValue: { input: null, fallback: "x" },
    fn: () => {
      const errors = [];
      const value = safeJson.safeJsonParse(null, { fallback: "x", onError: (error) => errors.push(error.message) });
      return { value, errors };
    },
    assertFn: (out) => {
      assert.equal(out.value, "x");
      assert.deepEqual(out.errors, ["safeJsonParse input must be a string"]);
    },
  });

  const dedupe = mods.toolCallDedupe;
  add({
    scenario: "toolcall-dedupe",
    fixture: "normalize-equivalent",
    pipeline: "v1-normalizeToolCallArgs",
    requires: ["toolCallDedupe"],
    opCount: 2,
    fixtureValue: { first: { query: "  Bitcoin    price   today  ", country: "id" }, second: { country: "id", query: "Bitcoin price today" } },
    fn: () => {
      const first = dedupe.normalizeToolCallArgs("web_search", { query: "  Bitcoin    price   today  ", country: "id" });
      const second = dedupe.normalizeToolCallArgs("web_search", { country: "id", query: "Bitcoin price today" });
      return { first, second, equal: first === second };
    },
    assertFn: (out) => {
      assert.equal(out.equal, true);
      assert.equal(out.first, '{"country":"id","query":"Bitcoin price today"}');
    },
  });
  add({
    scenario: "toolcall-dedupe",
    fixture: "normalize-url-and-string",
    pipeline: "v1-normalizeToolCallArgs",
    requires: ["toolCallDedupe"],
    opCount: 2,
    fixtureValue: { url: "HTTPS://Example.COM/News?id=1", format: " markdown ", raw: '{"b":2,"a":1}' },
    fn: () => ({
      url: dedupe.normalizeToolCallArgs("web_fetch", { url: "HTTPS://Example.COM/News?id=1", format: " markdown " }),
      raw: dedupe.normalizeToolCallArgs("web_search", '{"b":2,"a":1}'),
    }),
    assertFn: (out) => {
      assert.equal(out.url, '{"format":"markdown","url":"https://example.com/News?id=1"}');
      assert.equal(out.raw, '{"a":1,"b":2}');
    },
  });
  add({
    scenario: "toolcall-dedupe",
    fixture: "success-blocks",
    pipeline: "v1-shouldBlockDuplicateToolCall",
    requires: ["toolCallDedupe"],
    opCount: 3,
    fixtureValue: { tool: "web_search", query: "Bitcoin price" },
    fn: () => {
      const state = dedupe.createToolCallDedupeState();
      const args = dedupe.normalizeToolCallArgs("web_search", { query: "Bitcoin price" });
      const before = dedupe.shouldBlockDuplicateToolCall(state, "web_search", args);
      state.recordSuccess("web_search", args);
      const after = dedupe.shouldBlockDuplicateToolCall(state, "web_search", args);
      return { before, after };
    },
    assertFn: (out) => assert.deepEqual(out, { before: false, after: true }),
  });
  add({
    scenario: "toolcall-dedupe",
    fixture: "failure-retry",
    pipeline: "v1-shouldBlockDuplicateToolCall",
    requires: ["toolCallDedupe"],
    opCount: 4,
    fixtureValue: { tool: "web_fetch", url: "https://example.com/News?id=1" },
    fn: () => {
      const state = dedupe.createToolCallDedupeState();
      const args = dedupe.normalizeToolCallArgs("web_fetch", { url: "https://example.com/News?id=1" });
      const before = dedupe.shouldBlockDuplicateToolCall(state, "web_fetch", args);
      state.recordFailure("web_fetch", args);
      const afterFailure = dedupe.shouldBlockDuplicateToolCall(state, "web_fetch", args);
      state.recordSuccess("web_fetch", args);
      const afterSuccess = dedupe.shouldBlockDuplicateToolCall(state, "web_fetch", args);
      return { before, afterFailure, afterSuccess };
    },
    assertFn: (out) => assert.deepEqual(out, { before: false, afterFailure: false, afterSuccess: true }),
  });

  // ── services/ai/timeContext.js ────────────────────────────────────────
  const time = mods.timeContext;
  const fixedDate = new Date("2026-06-03T07:27:21.000Z");
  add({
    scenario: "time-parts",
    fixture: "fixed-wib",
    pipeline: "v1-getCurrentTimeParts",
    requires: ["timeContext"],
    fixtureValue: fixedDate.toISOString(),
    fn: () => time.getCurrentTimeParts(fixedDate),
    assertFn: (out) => {
      assert.equal(out.year, "2026");
      assert.equal(out.month, "06");
      assert.equal(out.day, "03");
      assert.equal(out.hour, "14");
      assert.equal(out.minute, "27");
      assert.equal(out.second, "21");
      assert.equal(out.weekday, "Wednesday");
    },
  });
  add({
    scenario: "time-format",
    fixture: "formats",
    pipeline: "v1-formatCurrentTime",
    requires: ["timeContext"],
    opCount: 5,
    fixtureValue: fixedDate.toISOString(),
    fn: () => ({
      default: time.formatCurrentTime({ date: fixedDate }),
      dateOnly: time.formatCurrentTime({ date: fixedDate, format: "YYYY-MM-DD" }),
      clock: time.formatCurrentTime({ date: fixedDate, format: "h:mm A" }),
      utcDate: time.formatCurrentTime({ date: fixedDate, timezone: "UTC", format: "YYYY-MM-DD" }),
      invalidZone: time.formatCurrentTime({ date: fixedDate, timezone: "WIB" }),
    }),
    assertFn: (out) => {
      assert.equal(out.default, "2026-06-03 14:27:21 (Rabu, Asia/Jakarta)");
      assert.equal(out.dateOnly, "2026-06-03");
      assert.match(out.clock, /2:27/);
      assert.match(out.clock, /PM/);
      assert.equal(out.utcDate, "2026-06-03");
      assert.equal(out.invalidZone, "2026-06-03 14:27:21 (Rabu, Asia/Jakarta)");
    },
  });
  add({
    scenario: "time-context",
    fixture: "fixed-wib",
    pipeline: "v1-buildCurrentTimeContext",
    requires: ["timeContext"],
    fixtureValue: fixedDate.toISOString(),
    fn: () => time.buildCurrentTimeContext(fixedDate),
    assertFn: (out) => {
      assert.equal(out, [
        "[CURRENT LOCAL TIME]",
        "Timezone: WIB / Asia/Jakarta",
        "Now: 2026-06-03 14:27:21 (Rabu, Asia/Jakarta)",
        "Use this as the authoritative current date/day/time for this chat turn unless the user asks for another timezone.",
        "Resolve relative dates like hari ini/tomorrow/besok/kemarin/kemaren/yesterday/this week from this timestamp before searching or answering. Never invent an older event year when the user means a recent relative day.",
      ].join("\n"));
    },
  });
  add({
    scenario: "time-tool",
    fixture: "default-and-overrides",
    pipeline: "v1-executeCurrentTimeTool",
    requires: ["timeContext"],
    opCount: 3,
    fixtureValue: fixedDate.toISOString(),
    fn: () => ({
      fallback: time.executeCurrentTimeTool({ date: fixedDate }),
      utc: time.executeCurrentTimeTool({ date: fixedDate, timezone: "UTC", format: "YYYY-MM-DD" }),
      invalidZone: time.executeCurrentTimeTool({ date: fixedDate, timezone: "WIB" }),
    }),
    assertFn: (out) => {
      assert.equal(out.fallback, "2026-06-03 14:27:21 (Rabu, Asia/Jakarta)");
      assert.equal(out.utc, "2026-06-03");
      assert.equal(out.invalidZone, "2026-06-03 14:27:21 (Rabu, Asia/Jakarta)");
    },
  });

  // ── services/ai/{aiToolRegistry,aiRuntimeCommands,aiCommandPolicy}.js ──
  const ai = mods.aiToolRegistry;
  const aiPolicy = mods.aiCommandPolicy;
  const aiRuntime = mods.aiRuntimeCommands;
  add({
    scenario: "ai-registry-categories",
    fixture: "context-matrix",
    pipeline: "v1-getEligibleToolCategories",
    requires: ["aiToolRegistry"],
    opCount: 7,
    fixtureValue: { contexts: ["empty", "image", "audio", "video", "pdf", "url", "all"] },
    fn: () => [
      ai.getEligibleToolCategories({}),
      ai.getEligibleToolCategories({ hasImage: true }),
      ai.getEligibleToolCategories({ hasAudio: true }),
      ai.getEligibleToolCategories({ hasVideo: true }),
      ai.getEligibleToolCategories({ hasPdfDocument: true }),
      ai.getEligibleToolCategories({ text: "lihat https://example.com" }),
      ai.getEligibleToolCategories({ hasImage: true, hasAudio: true, hasVideo: true, hasDocument: true, hasUrl: true }),
    ],
    assertFn: (out) => assert.deepEqual(out, [
      ["general"],
      ["general", "image"],
      ["general", "audio"],
      ["general", "video"],
      ["general", "document"],
      ["general", "url"],
      ["general", "image", "audio", "video", "document", "url"],
    ]),
  });

  const buildContexts = {
    general: {},
    image: { hasImage: true },
    audio: { hasAudio: true },
    video: { hasVideo: true },
    document: { hasPdfDocument: true },
    url: { text: "lihat https://example.com" },
    "group-admin": { isGroup: true, isBotAdmin: true, isOwner: true },
    "group-bot-admin": { isGroup: true, isBotAdmin: true },
  };
  const expectedBuildNames = {
    general: ["text2img", "textdoc", "remind", "checklist", "memory_save", "send_button", "ytdlp", "voice", "menu", "pinterest"],
    image: ["imageedit", "removebg", "objectdetection", "img2prompt", "remini", "animesearch", "sticker", "smeme", "convert_media"],
    audio: ["transcribe", "whatmusic", "convert_media"],
    video: ["videoenhance", "soundsticker", "sticker", "convert_media"],
    document: ["docask", "pdftext"],
    url: ["ssweb", "send_button", "ytdlp"],
    "group-admin": ["opengroup", "closegroup", "kick", "promote", "demote", "grouplink", "setdesc", "setname", "hidetag", "add", "toggle", "resetlink"],
    "group-bot-admin": [],
  };
  for (const [fixture, context] of Object.entries(buildContexts)) {
    add({
      scenario: "ai-registry-build",
      fixture,
      pipeline: "v1-buildAiAgentCommands",
      requires: ["aiToolRegistry"],
      fixtureValue: context,
      fn: () => {
        const commands = ai.buildAiAgentCommands(context);
        const names = commands.flatMap((command) => Array.isArray(command.output?.cmd) ? command.output.cmd : [command.output?.cmd]).filter(Boolean);
        return { names, count: commands.length, allDescribed: commands.every((command) => typeof command.description === "string" && command.description.length > 0) };
      },
      assertFn: (out) => {
        assert.ok(out.count > 0);
        assert.equal(out.allDescribed, true);
        for (const name of expectedBuildNames[fixture]) assert.ok(out.names.includes(name), `${fixture}: missing ${name}`);
        if (fixture === "general") {
          assert.ok(!out.names.includes("imageedit"));
          assert.ok(!out.names.includes("transcribe"));
          assert.ok(!out.names.includes("videoenhance"));
          assert.ok(!out.names.includes("docask"));
          assert.ok(!out.names.includes("ssweb"));
        }
        if (fixture === "image") assert.ok(!out.names.includes("transcribe"));
        if (fixture === "audio") assert.ok(!out.names.includes("imageedit"));
        if (fixture === "video") assert.ok(!out.names.includes("transcribe"));
        if (fixture === "document") assert.ok(!out.names.includes("imageedit"));
        if (fixture === "url") assert.ok(!out.names.includes("docask"));
        if (fixture === "group-bot-admin") assert.ok(!out.names.includes("opengroup"));
      },
    });
  }

  add({
    scenario: "ai-registry-normalize",
    fixture: "aliases",
    pipeline: "v1-normalizeAiCommand",
    requires: ["aiToolRegistry"],
    opCount: 5,
    fixtureValue: { commands: ["YTM4A", "todo", ["PLAY"], "  REmind ", ""] },
    fn: () => [
      ai.normalizeAiCommand({ cmd: "YTM4A" }),
      ai.normalizeAiCommand({ cmd: "todo" }),
      ai.normalizeAiCommand({ cmd: ["PLAY"] }),
      ai.normalizeAiCommand({ cmd: "  REmind " }),
      ai.normalizeAiCommand({ cmd: "" }),
    ],
    assertFn: (out) => assert.deepEqual(out, ["ytdlp", "checklist", "ytdlp", "remind", ""]),
  });
  add({
    scenario: "ai-registry-names",
    fixture: "command-list",
    pipeline: "v1-getAiCommandNames",
    requires: ["aiToolRegistry"],
    fixtureValue: { commands: [{ output: { cmd: ["A", "b"] } }, { output: { cmd: "pixiv_safe" } }, { output: { cmd: "menu" } }, {}] },
    fn: () => [...ai.getAiCommandNames([{ output: { cmd: ["A", "b"] } }, { output: { cmd: "pixiv_safe" } }, { output: { cmd: "menu" } }, {}])].sort(),
    assertFn: (out) => assert.deepEqual(out, ["a", "b", "menu", "pixiv", "pixiv_safe"]),
  });
  add({
    scenario: "ai-registry-allowed",
    fixture: "policy-matrix",
    pipeline: "v1-isAiCommandAllowed",
    requires: ["aiToolRegistry"],
    opCount: 21,
    fixtureValue: { cases: ["text", "imageedit", "videoenhance", "sticker", "convert_media", "soundsticker", "pinterest", "menu", "text2img", "opengroup", "kick", "grouplink", "toggle", "unknown"] },
    fn: () => {
      const offered = (names) => new Set(names);
      const groupAdmin = { isGroup: true, isBotAdmin: true, isOwner: true };
      const self = {
        isGroup: true,
        isBotAdmin: true,
        senderId: "628111@s.whatsapp.net",
        kickTarget: "628111@s.whatsapp.net",
      };
      const other = {
        isGroup: true,
        isBotAdmin: true,
        senderId: "628111@s.whatsapp.net",
        kickTarget: "628222@s.whatsapp.net",
      };
      return [
        ai.isAiCommandAllowed("text", {}),
        ai.isAiCommandAllowed("imageedit", { hasImage: true }, offered(["imageedit"])),
        ai.isAiCommandAllowed("imageedit", { hasImage: true }, offered([])),
        ai.isAiCommandAllowed("videoenhance", { hasVideo: true }, offered(["videoenhance"])),
        ai.isAiCommandAllowed("sticker", { hasSticker: true }, offered(["sticker"])),
        ai.isAiCommandAllowed("convert_media", { hasAudio: true }, offered(["convert_media"])),
        ai.isAiCommandAllowed("soundsticker", { hasVideo: true }, offered(["soundsticker"])),
        ai.isAiCommandAllowed("pinterest", {}),
        ai.isAiCommandAllowed("menu", {}),
        ai.isAiCommandAllowed("text2img", {}, offered(["text2img"])),
        ai.isAiCommandAllowed("text2img", {}, offered([])),
        ai.isAiCommandAllowed("opengroup", groupAdmin),
        ai.isAiCommandAllowed("opengroup", { isGroup: true, isBotAdmin: true, isOwner: false }),
        ai.isAiCommandAllowed("kick", groupAdmin),
        ai.isAiCommandAllowed("kick", self),
        ai.isAiCommandAllowed("kick", other),
        ai.isAiCommandAllowed("grouplink", { isGroup: true, isBotAdmin: true }),
        ai.isAiCommandAllowed("grouplink", { isGroup: true, isBotAdmin: false }),
        ai.isAiCommandAllowed("toggle", groupAdmin),
        ai.isAiCommandAllowed("toggle", { isGroup: true, isBotAdmin: true }),
        ai.isAiCommandAllowed("unknown", {}),
      ];
    },
    assertFn: (out) => assert.deepEqual(out, [
      true, true, false, true, true, true, true, true, true, true, false,
      true, false, true, true, false, true, false, true, false, false,
    ]),
  });
  add({
    scenario: "ai-registry-deny",
    fixture: "messages",
    pipeline: "v1-getAiCommandDenyMessage",
    requires: ["aiToolRegistry"],
    opCount: 3,
    fixtureValue: { commands: ["kick", "grouplink", "unknown"] },
    fn: () => [
      ai.getAiCommandDenyMessage("kick"),
      ai.getAiCommandDenyMessage("grouplink"),
      ai.getAiCommandDenyMessage("unknown"),
    ],
    assertFn: (out) => assert.deepEqual(out, [
      "yang itu cuma bisa admin/owner grup.",
      "bot belum jadi admin di grup ini, jadi gabisa ambil link.",
      "ulang aja pake pertanyaan biasa (mis. jadwal / harga / info), nanti gua jawab langsung.",
    ]),
  });

  // Declaration surfaces are exercised through build/eligibility above; assert
  // their frozen shape once so a missing/empty policy table is never silently
  // treated as a successful benchmark.
  add({
    scenario: "ai-registry-declarations",
    fixture: "frozen-tables",
    pipeline: "v1-declaration-shape",
    requires: ["aiToolRegistry", "aiRuntimeCommands", "aiCommandPolicy"],
    fixtureValue: { runtimeTools: "table", safeRuntime: "set", policy: "sets" },
    fn: () => ({
      runtimeTools: Object.keys(aiRuntime.AI_RUNTIME_TOOLS),
      safeRuntime: [...aiRuntime.AI_SAFE_RUNTIME_COMMANDS],
      modelDriven: [...aiPolicy.MODEL_DRIVEN_SAFE_COMMANDS],
      public: [...aiPolicy.PUBLIC_AI_COMMANDS],
      registryKeys: Object.keys(ai.AI_TOOL_CONTEXT_REGISTRY),
    }),
    assertFn: (out) => {
      assert.deepEqual(out.runtimeTools.sort(), ["afk", "animesearch", "docinfo", "getchid", "hextorgba", "img2prompt", "infogc", "objectdetection", "pdftext", "pinsticker", "profile", "reactionmenu", "remini", "removebg", "rgbatohex", "stats", "ssweb", "text2img", "textdoc", "tourl", "transcribe", "whatmusic"].sort());
      assert.ok(out.safeRuntime.includes("text2img"));
      assert.ok(out.modelDriven.includes("pinterest"));
      assert.ok(out.public.includes("menu"));
      assert.deepEqual(out.registryKeys.sort(), ["audio", "document", "general", "image", "url", "video"]);
    },
  });

  // ── toolkit/ai/actionMemory.js (fake memory only) ───────────────────────
  const memory = mods.actionMemory;
  const futureExp = 4102444800000; // 2100-01-01, safely after Date.now()
  add({
    scenario: "action-memory-get",
    fixture: "fresh-and-expired",
    pipeline: "v1-getRecentBotActions",
    requires: ["actionMemory"],
    fixtureValue: { fresh: 3, expired: 1, limit: 2 },
    setup: () => {
      const mem = makeFakeMemory();
      mem.setItem("chatA", memory.ACTION_MEMORY_KEY, [
        { type: "old", exp: 1 },
        { type: "one", exp: futureExp },
        { type: "two", exp: futureExp },
        { type: "three", exp: futureExp },
      ]);
      return { mem };
    },
    fn: (ctx) => memory.getRecentBotActions(ctx.mem, "chatA", { limit: 2 }),
    assertFn: (out, ctx) => {
      assert.deepEqual(out.map((action) => action.type), ["two", "three"]);
      assert.equal(ctx.mem.raw("chatA", memory.ACTION_MEMORY_KEY).length, 2);
    },
  });
  add({
    scenario: "action-memory-append",
    fixture: "ring-limit",
    pipeline: "v1-appendBotAction",
    requires: ["actionMemory"],
    fixtureValue: { limit: 2, action: { type: "test", status: "ok", ttlMs: 60000 } },
    setup: () => {
      const mem = makeFakeMemory();
      mem.setItem("chatA", memory.ACTION_MEMORY_KEY, [{ type: "test", exp: futureExp }]);
      return { mem };
    },
    fn: (ctx) => memory.appendBotAction(ctx.mem, "chatA", { type: "test", status: "ok", ttlMs: 60000 }, { limit: 2 }),
    assertFn: (out, ctx) => {
      assert.equal(out.length, 2);
      assert.deepEqual(out.map((action) => action.type), ["test", "test"]);
      assert.equal(ctx.mem.raw("chatA", memory.ACTION_MEMORY_KEY).length, 2);
    },
  });
  add({
    scenario: "action-memory-format",
    fixture: "full-and-empty",
    pipeline: "v1-formatBotActionsForPrompt",
    requires: ["actionMemory"],
    opCount: 2,
    fixtureValue: { actions: 2 },
    fn: () => ({
      empty: memory.formatBotActionsForPrompt([]),
      full: memory.formatBotActionsForPrompt([
        {
          type: "imageedit", status: "ok", source: "image", query: "kucing", title: "Kucing",
          url: "https://example.com/x", detail: "done", count: 2, page: 1,
          retryAvailable: true, sources: ["a", "b"], exp: futureExp,
        },
        { type: "voice", status: "info", exp: futureExp },
      ]),
    }),
    assertFn: (out) => {
      assert.equal(out.empty, "");
      assert.equal(out.full, [
        "- imageedit | status=ok | source=image | query=\"kucing\" | title=\"Kucing\" | count=2 | page=1 | retryAvailable=true | detail=\"done\" | sources=a, b",
        "- voice | status=info",
      ].join("\n"));
    },
  });

  // ── toolkit/downloaders/shared.js + helpers/Events/downloader/formatting.js ─
  const shared = mods.downloaderShared;
  const fmt = mods.downloaderFormatting;
  add({
    scenario: "downloader-format-bytes",
    fixture: "matrix",
    pipeline: "v1-formatBytes",
    requires: ["downloaderShared"],
    opCount: 9,
    fixtureValue: { values: [0, -5, 1, 1023, 1024, 1536, 1048576, 1073741824, 1099511627776] },
    fn: () => [0, -5, 1, 1023, 1024, 1536, 1048576, 1073741824, 1099511627776].map((value) => shared.formatBytes(value)),
    assertFn: (out) => assert.deepEqual(out, ["0 B", "0 B", "1 B", "1023 B", "1.0 KB", "1.5 KB", "1.0 MB", "1.0 GB", "1024.0 GB"]),
  });
  add({
    scenario: "downloader-queue",
    fixture: "saturation",
    pipeline: "v1-queueSaturation",
    requires: ["downloaderShared"],
    opCount: 5,
    fixtureValue: { cases: [[0, 10], [7, 10], [8, 10], [9, 10], [10, 10]] },
    fn: () => [[0, 10], [7, 10], [8, 10], [9, 10], [10, 10]].map(([queued, max]) => shared.queueSaturation(queued, max)),
    assertFn: (out) => assert.deepEqual(out, ["available", "available", "near_capacity", "near_capacity", "full"]),
  });
  add({
    scenario: "downloader-queue",
    fixture: "monitor-snapshot",
    pipeline: "v1-createQueueMonitor",
    requires: ["downloaderShared"],
    fixtureValue: { waits: [100, 300], active: 1, queued: 2, now: 5000 },
    setup: () => {
      const monitor = shared.createQueueMonitor(() => ({ maxConcurrent: 2, maxQueueLength: 10 }));
      monitor.recordWait(100);
      monitor.recordWait(300);
      return { monitor };
    },
    fn: (ctx) => ctx.monitor.snapshot({
      activeJobs: 1,
      jobQueue: [{ enqueuedAt: 4000 }, { enqueuedAt: 4500 }],
      now: 5000,
    }),
    assertFn: (out) => assert.deepEqual(out, {
      active: 1, queued: 2, max: 2, maxConcurrent: 2, maxQueueLength: 10,
      averageWaitMs: 200, averageQueueWaitMs: 200, oldestWaitMs: 1000, oldestQueuedWaitMs: 1000,
      saturation: "available", saturated: false, nearCapacity: false,
      activeJobs: 1, queuedJobs: 2,
    }),
  });

  add({
    scenario: "downloader-env",
    fixture: "clean-ytdlp-max",
    pipeline: "v1-maxDownloaderBytes",
    requires: ["downloaderFormatting"],
    opCount: 4,
    fixtureValue: { values: [null, "10", "150", "2000"] },
    fn: () => {
      const previous = process.env.YTDLP_MAX_MB;
      const values = [undefined, "10", "150", "2000"];
      const results = [];
      try {
        for (const value of values) {
          if (value === undefined) delete process.env.YTDLP_MAX_MB;
          else process.env.YTDLP_MAX_MB = value;
          results.push(fmt.maxDownloaderBytes());
        }
      } finally {
        if (previous === undefined) delete process.env.YTDLP_MAX_MB;
        else process.env.YTDLP_MAX_MB = previous;
      }
      return results;
    },
    assertFn: (out) => assert.deepEqual(out, [157286400, 10485760, 157286400, 2097152000]),
    note: "controlled clean YTDLP_MAX_MB fixture (unset/10/150/2000); original env value restored after every timed batch",
  });
  add({
    scenario: "downloader-error-transform",
    fixture: "known-branches",
    pipeline: "v1-transformErrorMessage",
    requires: ["downloaderFormatting"],
    opCount: 7,
    fixtureValue: { errors: ["rate_limited", "no-video", "cannot-parse", "unsupported", "timeout", "too-large", "private"] },
    fn: () => [
      fmt.transformErrorMessage({ kind: "rate_limited" }, "download"),
      fmt.transformErrorMessage(new Error("No video could be found"), "youtube"),
      fmt.transformErrorMessage(new Error("cannot parse data"), "tiktok"),
      fmt.transformErrorMessage(new Error("Unsupported URL"), "download"),
      fmt.transformErrorMessage(new Error("timeout"), "download"),
      fmt.transformErrorMessage(new Error("file terlalu besar"), "download"),
      fmt.transformErrorMessage(new Error("private"), "download"),
    ],
    assertFn: (out) => assert.deepEqual(out, [
      "download lagi rate-limit (429), coba lagi 10-15 menit lagi",
      "wah fitur download youtube lagi error nih",
      "gagal download, platformnya lagi bermasalah",
      "link ini ga bisa didownload",
      "lama banget nih, timeout",
      "file kegedean, ga bisa didownload",
      "video private atau udah dihapus",
    ]),
  });
  add({
    scenario: "downloader-error-transform",
    fixture: "generic-fallback",
    pipeline: "v1-transformErrorMessage",
    requires: ["downloaderFormatting"],
    fixtureValue: "unknown failure",
    fn: () => fmt.transformErrorMessage(new Error("unknown failure"), "download"),
    assertFn: (out) => assert.ok(["gagal download cuy", "error nih, coba lagi ntar", "ga bisa didownload", "link nya bermasalah"].includes(out)),
  });
  add({
    scenario: "downloader-mode",
    fixture: "commands",
    pipeline: "v1-ytDlpMode",
    requires: ["downloaderFormatting"],
    opCount: 9,
    fixtureValue: { commands: ["yt", "youtube", "soundcloud", "sc", "ytmp3", "play", "ytm4a", "playvn", "unknown"] },
    fn: () => ["yt", "youtube", "soundcloud", "sc", "ytmp3", "play", "ytm4a", "playvn", "unknown"].map((cmd) => fmt.ytDlpMode(cmd)),
    assertFn: (out) => assert.deepEqual(out, [
      { kind: "video" },
      { kind: "video" },
      { kind: "audio", audioFormat: "m4a" },
      { kind: "audio", audioFormat: "m4a" },
      { kind: "audio", audioFormat: "mp3", asDocument: true },
      { kind: "audio", audioFormat: "m4a" },
      { kind: "audio", audioFormat: "m4a" },
      { kind: "audio", audioFormat: "m4a", ptt: true },
      { kind: "video" },
    ]),
  });
  add({
    scenario: "downloader-url",
    fixture: "matrix",
    pipeline: "v1-isUrlInput",
    requires: ["downloaderFormatting"],
    opCount: 5,
    fixtureValue: { values: ["https://example.com/a", "ftp://example.com/x", "", "not a url", "example.com"] },
    fn: () => ["https://example.com/a", "ftp://example.com/x", "", "not a url", "example.com"].map((value) => fmt.isUrlInput(value)),
    assertFn: (out) => assert.deepEqual(out, [true, true, false, false, false]),
  });
  add({
    scenario: "downloader-count",
    fixture: "matrix",
    pipeline: "v1-formatCount",
    requires: ["downloaderFormatting"],
    opCount: 16,
    fixtureValue: { values: [0, -1, 999, 1000, 1234, 999999, 1000000, 1500000] },
    fn: () => ({
      count: [0, -1, 999, 1000, 1234, 999999, 1000000, 1500000].map((value) => fmt.formatCount(value)),
      short: [0, -1, 999, 1000, 1234, 999999, 1000000, 1500000].map((value) => fmt.formatShortCount(value)),
    }),
    assertFn: (out) => {
      assert.deepEqual(out.count, ["-", "-", "999", "1.0K", "1.2K", "1000.0K", "1.0M", "1.5M"]);
      assert.deepEqual(out.short, out.count);
    },
  });
  add({
    scenario: "downloader-duration",
    fixture: "matrix",
    pipeline: "v1-formatDuration",
    requires: ["downloaderFormatting"],
    opCount: 7,
    fixtureValue: { values: [0, "NA", 65, 3600, 3661, "abc", "65"] },
    fn: () => [0, "NA", 65, 3600, 3661, "abc", "65"].map((value) => fmt.formatDuration(value)),
    assertFn: (out) => assert.deepEqual(out, ["-", "-", "1:05", "1:00:00", "1:01:01", "-", "1:05"]),
  });
  add({
    scenario: "downloader-date",
    fixture: "matrix",
    pipeline: "v1-formatUploadDate",
    requires: ["downloaderFormatting"],
    opCount: 3,
    fixtureValue: { values: ["", "NA", "20260603"] },
    fn: () => ["", "NA", "20260603"].map((value) => fmt.formatUploadDate(value)),
    assertFn: (out) => assert.deepEqual(out, ["-", "-", "2026-06-03"]),
  });
  add({
    scenario: "downloader-gallery-size",
    fixture: "matrix",
    pipeline: "v1-formatGallerySize",
    requires: ["downloaderFormatting"],
    opCount: 4,
    fixtureValue: { cases: [[], [{ sizeBytes: 0 }], [{ sizeBytes: 1024 }, { sizeBytes: 2048 }], [{ size: 512 }]] },
    fn: () => [
      fmt.formatGallerySize([]),
      fmt.formatGallerySize([{ sizeBytes: 0 }]),
      fmt.formatGallerySize([{ sizeBytes: 1024 }, { sizeBytes: 2048 }]),
      fmt.formatGallerySize([{ size: 512 }]),
    ],
    assertFn: (out) => assert.deepEqual(out, ["-", "1 media", "3.0 KB", "512 B"]),
  });
  add({
    scenario: "downloader-delivery-metadata",
    fixture: "nested-gallery",
    pipeline: "v1-normalizeDeliveryMetadata",
    requires: ["downloaderFormatting"],
    fixtureValue: {
      title: "Source Title",
      uploader: "Source Uploader",
      metadata: { gallery: { view_count: 10, like_count: 5, duration: 66, upload_date: "20260603" } },
    },
    fn: () => {
      const source = {
        title: "Source Title",
        uploader: "Source Uploader",
        metadata: { gallery: { view_count: 10, like_count: 5, duration: 66, upload_date: "20260603" } },
      };
      return fmt.normalizeDeliveryMetadata(source, {});
    },
    assertFn: (out) => assert.deepEqual(out, {
      title: "Source Title",
      uploader: "Source Uploader",
      view_count: 10,
      like_count: 5,
      duration: 66,
      upload_date: "20260603",
    }),
  });
  add({
    scenario: "downloader-caption",
    fixture: "full-fields",
    pipeline: "v1-buildCaption",
    requires: ["downloaderFormatting"],
    fixtureValue: {
      title: "Judul", uploader: "Uploader", view_count: 1234, like_count: 1500000,
      duration: 65, upload_date: "20260603", sizeText: "1.5 MB", platform: "youtube",
    },
    fn: () => fmt.buildCaption({
      title: "Judul", uploader: "Uploader", view_count: 1234, like_count: 1500000,
      duration: 65, upload_date: "20260603",
    }, "1.5 MB", "youtube"),
    assertFn: (out) => assert.equal(out, [
      "╭─⬡〔 ✦ *YOUTUBE* 〕─⬡",
      "│ ▸ title: Judul",
      "│ ▸ uploader: Uploader",
      "│ ▸ views: 1.2K",
      "│ ▸ likes: 1.5M",
      "│ ▸ duration: 1:05",
      "│ ▸ uploaded: 2026-06-03",
      "│ ▸ size: 1.5 MB",
      "╰─⬡",
    ].join("\n")),
  });
  add({
    scenario: "downloader-gallery-caption",
    fixture: "two-items",
    pipeline: "v1-buildGalleryCaption",
    requires: ["downloaderFormatting"],
    fixtureValue: { title: "Galeri", author: "Budi", platform: "tiktok", items: 2 },
    fn: () => fmt.buildGalleryCaption({
      title: "Galeri",
      author: "Budi",
      platform: "tiktok",
      items: [{ sizeBytes: 1024 }, { sizeBytes: 2048 }],
      metadata: { gallery: { title: "Galeri", uploader: "Budi" } },
    }, "tiktok"),
    assertFn: (out) => assert.equal(out, [
      "╭─⬡〔 ✦ *TIKTOK* 〕─⬡",
      "│ ▸ title: Galeri",
      "│ ▸ uploader: Budi",
      "│ ▸ size: 3.0 KB",
      "╰─⬡",
    ].join("\n")),
  });
  add({
    scenario: "downloader-api-payload",
    fixture: "resolved-and-empty",
    pipeline: "v1-apiPayloadToResolvedMedia",
    requires: ["downloaderFormatting"],
    opCount: 2,
    fixtureValue: { items: 1, empty: 0 },
    fn: () => ({
      resolved: fmt.apiPayloadToResolvedMedia({
        platform: "youtube",
        sourceUrl: "https://youtu.be/x",
        items: [{ url: "https://example.com/v.mp4" }],
        title: "T",
        uploader: "U",
        like_count: 2,
        view_count: 3,
        thumbnail: "https://example.com/t.jpg",
      }),
      empty: fmt.apiPayloadToResolvedMedia({ platform: "tiktok", sourceUrl: "https://tiktok.com/x", items: [] }),
    }),
    assertFn: (out) => {
      assert.equal(out.resolved.platform, "youtube");
      assert.equal(out.resolved.resolver, "api");
      assert.equal(out.resolved.status, "resolved");
      assert.equal(out.resolved.author, "U");
      assert.equal(out.resolved.metadata.gallery.like_count, 2);
      assert.equal(out.empty.status, "empty");
    },
  });
  add({
    scenario: "downloader-first-string",
    fixture: "nested",
    pipeline: "v1-firstString",
    requires: ["downloaderFormatting"],
    fixtureValue: { values: ["", null, ["", { username: "budi" }], "fallback"] },
    fn: () => fmt.firstString("", null, ["", { username: "budi" }], "fallback"),
    assertFn: (out) => assert.equal(out, "budi"),
  });
  add({
    scenario: "downloader-tiktok-media",
    fixture: "image-and-video",
    pipeline: "v1-normalizeTikTokMediaItems",
    requires: ["downloaderFormatting"],
    opCount: 2,
    fixtureValue: { image: 2, video: 1 },
    fn: () => ({
      image: fmt.normalizeTikTokMediaItems({
        type: "image",
        media: [{ url: "https://img/1.jpg" }, { downloadUrl: "https://img/2.jpg" }, null],
      }),
      video: fmt.normalizeTikTokMediaItems({
        type: "video",
        video: { url: "https://v/1.mp4" },
        media: [null, { url: "https://v/fallback.mp4" }],
      }),
    }),
    assertFn: (out) => {
      assert.deepEqual(out.image, [
        { kind: "image", url: "https://img/1.jpg", fileName: "tiktok-01.jpg", mimeType: "image/jpeg" },
        { kind: "image", url: "https://img/2.jpg", fileName: "tiktok-02.jpg", mimeType: "image/jpeg" },
      ]);
      assert.deepEqual(out.video, [{ kind: "video", url: "https://v/1.mp4", fileName: "tiktok.mp4", mimeType: "video/mp4" }]);
    },
  });
  add({
    scenario: "downloader-tiktok-audio",
    fixture: "nested",
    pipeline: "v1-normalizeTikTokAudioUrl",
    requires: ["downloaderFormatting"],
    opCount: 3,
    fixtureValue: { audio: "https://audio/1.m4a", music: "https://music/2.m4a" },
    fn: () => ({
      audio: fmt.normalizeTikTokAudioUrl({ audio: { url: "https://audio/1.m4a" } }),
      music: fmt.normalizeTikTokAudioUrl({ music: { playUrl: "https://music/2.m4a" } }),
      none: fmt.normalizeTikTokAudioUrl({}),
    }),
    assertFn: (out) => assert.deepEqual(out, { audio: "https://audio/1.m4a", music: "https://music/2.m4a", none: "" }),
  });
  add({
    scenario: "downloader-api-media",
    fixture: "mixed",
    pipeline: "v1-normalizeApiMediaItems",
    requires: ["downloaderFormatting"],
    fixtureValue: { items: 5 },
    fn: () => fmt.normalizeApiMediaItems([
      { type: "video", url: "https://x/a.mp4", fileName: "custom.mp4" },
      { type: "image", url: "https://x/b", mimeType: "image/png" },
      { url: "https://x/c.webm" },
      {},
      null,
    ]),
    assertFn: (out) => assert.deepEqual(out, [
      { kind: "video", url: "https://x/a.mp4", fileName: "custom.mp4", mimeType: "video/mp4" },
      { kind: "image", url: "https://x/b", fileName: "media-02.jpg", mimeType: "image/png" },
      { kind: "video", url: "https://x/c.webm", fileName: "media-03.mp4", mimeType: "video/mp4" },
    ]),
  });

  // ── real v1 SqliteDocumentStore, isolated synthetic databases ──────────
  const sqliteClient = mods.sqliteClient;
  const profileCollectionName = "user_profiles";
  const checklistCollectionName = checklists?.PERSONAL_CHECKLISTS_COLLECTION || "personal_checklists";
  const reminderCollectionName = reminders?.PERSONAL_REMINDERS_COLLECTION || "personal_reminders";
  const fixedNowMs = Date.parse("2026-06-03T07:27:21.000Z");
  const fixedNow = new Date(fixedNowMs);

  const syntheticDbPath = (kind, tag) => {
    if (kind === "memory") return ":memory:";
    const candidate = path.join(process.cwd(), "tmp", `synthetic-v1-${tag}.sqlite`);
    assert.ok(path.isAbsolute(candidate));
    assert.equal(path.dirname(candidate), path.join(process.cwd(), "tmp"));
    assert.ok(!candidate.startsWith("/opt/"), "synthetic DB must be outside /opt");
    return candidate;
  };

  const makeStore = async (kind, tag) => {
    const Store = sqliteClient?.SqliteDocumentStore;
    assert.equal(typeof Store, "function", "SqliteDocumentStore unavailable");
    const dbPath = syntheticDbPath(kind, tag);
    if (kind === "wal") await fsp.mkdir(path.dirname(dbPath), { recursive: true });
    const store = new Store({ dbPath });
    store.connect();
    return { store, dbPath, kind };
  };

  const seedProfiles = async (store, count) => {
    const collection = store.collection(profileCollectionName);
    await collection._ensure();
    await store._conn.runInTransaction(() => {
      const sql = `INSERT INTO "${profileCollectionName}" (_id, doc) VALUES (?, ?)`;
      for (let i = 0; i < count; i += 1) {
        const jid = `profile-${String(i).padStart(5, "0")}@s.whatsapp.net`;
        const doc = { jid, pushName: `Synthetic ${i}`, xp: i * 3, extra: { tag: "bench", index: i } };
        store._conn.run(sql, [`profile-${i}`, JSON.stringify(doc)]);
      }
    });
    return collection;
  };

  for (const kind of ["memory", "wal"]) {
    for (const count of [100, 10000]) {
      const targetIndex = Math.floor(count / 2);
      const targetJid = `profile-${String(targetIndex).padStart(5, "0")}@s.whatsapp.net`;
      const fixtureValue = {
        kind, count, collection: profileCollectionName, targetJid,
        note: "real v1 JSON document scan via CollectionFacade.findOne",
      };
      add({
        scenario: "store-profile-find",
        fixture: `${kind}-${count}`,
        pipeline: "v1-store-findOne-profile",
        requires: ["sqliteClient"],
        fixtureValue,
        setup: async () => {
          const ctx = await makeStore(kind, `${kind}-${count}-find`);
          ctx.collection = await seedProfiles(ctx.store, count);
          return ctx;
        },
        fn: (ctx) => ctx.collection.findOne({ jid: targetJid }),
        assertFn: (out) => {
          assert.ok(out);
          assert.equal(out.jid, targetJid);
          assert.equal(out.pushName, `Synthetic ${targetIndex}`);
          assert.equal(out.xp, targetIndex * 3);
          assert.deepEqual(out.extra, { tag: "bench", index: targetIndex });
        },
        note: "REAL v1 SqliteDocumentStore; findOne loads all JSON rows and scans, so this is a document-scan comparison, not a SQL point-lookup claim",
      });
      add({
        scenario: "store-profile-update",
        fixture: `${kind}-${count}`,
        pipeline: "v1-store-findOneAndUpdate-profile",
        requires: ["sqliteClient"],
        fixtureValue: { ...fixtureValue, note: "real v1 JSON document scan plus transactional update" },
        setup: async () => {
          const ctx = await makeStore(kind, `${kind}-${count}-update`);
          ctx.collection = await seedProfiles(ctx.store, count);
          return ctx;
        },
        fn: (ctx) => ctx.collection.findOneAndUpdate(
          { jid: targetJid },
          { $set: { xp: 424242, pushName: "Updated Synthetic" } },
          { returnDocument: "after" },
        ),
        assertFn: (out) => {
          assert.ok(out);
          assert.equal(out.jid, targetJid);
          assert.equal(out.xp, 424242);
          assert.equal(out.pushName, "Updated Synthetic");
        },
        note: "REAL v1 SqliteDocumentStore; idempotent $set keeps repeated batches comparable",
      });
    }
  }

  const makePersonalStore = async (tag) => {
    const ctx = await makeStore("wal", `personal-${tag}`);
    await ctx.store.collection(checklistCollectionName)._ensure();
    await ctx.store.collection(reminderCollectionName)._ensure();
    return ctx;
  };
  const resetCollection = async (store, name, docs) => {
    const collection = store.collection(name);
    await collection.deleteMany({});
    if (docs.length) await collection.insertMany(docs);
  };
  const checklistDoc = (id, updatedOffset = 0) => ({
    checklistId: id,
    ownerJid: "owner-store@s.whatsapp.net",
    title: "Belanja",
    items: [
      { itemId: "itm_1", text: "beras", done: false, doneAt: null },
      { itemId: "itm_2", text: "telur", done: false, doneAt: null },
    ],
    status: "active",
    createdAt: fixedNow,
    updatedAt: new Date(fixedNowMs + updatedOffset),
  });
  const reminderDoc = (id, status = "pending", dueOffset = 60000) => ({
    reminderId: id,
    ownerJid: "owner-store@s.whatsapp.net",
    chatJid: "chat@s.whatsapp.net",
    sourceChatJid: "group@g.us",
    text: "minum obat",
    dueAt: new Date(fixedNowMs + dueOffset),
    timeZone: "Asia/Jakarta",
    status,
    attempts: 0,
    lastError: "",
    createdAt: fixedNow,
    updatedAt: fixedNow,
    sentAt: null,
  });

  add({
    scenario: "store-checklist-create",
    fixture: "wal-real-store",
    pipeline: "v1-createChecklist",
    requires: ["sqliteClient", "checklists"],
    maxBatch: 1,
    fixtureValue: { collection: checklistCollectionName, reset: "empty" },
    setup: () => makePersonalStore("checklist-create"),
    reset: (ctx) => resetCollection(ctx.store, checklistCollectionName, []),
    fn: (ctx) => checklists.createChecklist({
      appData: ctx.store,
      ownerJid: "owner-store@s.whatsapp.net",
      title: "Belanja",
      items: ["beras", "telur"],
      now: fixedNow,
    }),
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.match(out.checklist.checklistId, /^chk_[a-f0-9]{8}$/);
      assert.equal(out.checklist.status, "active");
      assert.deepEqual(out.checklist.items.map((item) => item.text), ["beras", "telur"]);
    },
  });
  add({
    scenario: "store-checklist-list",
    fixture: "wal-real-store",
    pipeline: "v1-listActiveChecklists",
    requires: ["sqliteClient", "checklists"],
    fixtureValue: { collection: checklistCollectionName, docs: 3 },
    setup: () => makePersonalStore("checklist-list"),
    reset: (ctx) => resetCollection(ctx.store, checklistCollectionName, [
      checklistDoc("chk_11111111", 0),
      checklistDoc("chk_22222222", 1000),
      checklistDoc("chk_33333333", 2000),
    ]),
    fn: (ctx) => checklists.listActiveChecklists({ appData: ctx.store, ownerJid: "owner-store@s.whatsapp.net", limit: 10 }),
    assertFn: (out) => {
      assert.equal(out.length, 3);
      assert.deepEqual(out.map((doc) => doc.checklistId), ["chk_33333333", "chk_22222222", "chk_11111111"]);
    },
  });
  add({
    scenario: "store-checklist-tick",
    fixture: "wal-real-store",
    pipeline: "v1-markChecklistItemDone",
    requires: ["sqliteClient", "checklists"],
    maxBatch: 1,
    fixtureValue: { collection: checklistCollectionName, selector: "2" },
    setup: () => makePersonalStore("checklist-tick"),
    reset: (ctx) => resetCollection(ctx.store, checklistCollectionName, [checklistDoc("chk_11111111")]),
    fn: (ctx) => checklists.markChecklistItemDone({
      appData: ctx.store,
      ownerJid: "owner-store@s.whatsapp.net",
      checklistId: "chk_11111111",
      itemSelector: "2",
      now: fixedNow,
    }),
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.item.itemId, "itm_2");
      assert.equal(out.item.done, true);
      assert.equal(out.checklist.status, "active");
    },
  });
  add({
    scenario: "store-checklist-archive",
    fixture: "wal-real-store",
    pipeline: "v1-archiveChecklist",
    requires: ["sqliteClient", "checklists"],
    maxBatch: 1,
    fixtureValue: { collection: checklistCollectionName, id: "chk_11111111" },
    setup: () => makePersonalStore("checklist-archive"),
    reset: (ctx) => resetCollection(ctx.store, checklistCollectionName, [checklistDoc("chk_11111111")]),
    fn: (ctx) => checklists.archiveChecklist({
      appData: ctx.store,
      ownerJid: "owner-store@s.whatsapp.net",
      checklistId: "chk_11111111",
      now: fixedNow,
    }),
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.checklist.status, "archived");
    },
  });

  add({
    scenario: "store-reminder-create",
    fixture: "wal-real-store",
    pipeline: "v1-createReminder",
    requires: ["sqliteClient", "reminders"],
    maxBatch: 1,
    fixtureValue: { collection: reminderCollectionName, reset: "empty" },
    setup: () => makePersonalStore("reminder-create"),
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, []),
    fn: (ctx) => reminders.createReminder({
      appData: ctx.store,
      ownerJid: "owner-store@s.whatsapp.net",
      chatJid: "chat@s.whatsapp.net",
      sourceChatJid: "group@g.us",
      text: "minum obat",
      dueAt: new Date(fixedNowMs + 60000),
      now: fixedNow,
    }),
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.match(out.reminder.reminderId, /^rmd_[a-f0-9]{8}$/);
      assert.equal(out.reminder.status, "pending");
    },
  });
  add({
    scenario: "store-reminder-list",
    fixture: "wal-real-store",
    pipeline: "v1-listPendingReminders",
    requires: ["sqliteClient", "reminders"],
    fixtureValue: { collection: reminderCollectionName, docs: 3 },
    setup: () => makePersonalStore("reminder-list"),
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [
      reminderDoc("rmd_11111111", "pending", 60000),
      reminderDoc("rmd_22222222", "sending", 120000),
      reminderDoc("rmd_33333333", "failed", 180000),
    ]),
    fn: (ctx) => reminders.listPendingReminders({ appData: ctx.store, ownerJid: "owner-store@s.whatsapp.net", limit: 20 }),
    assertFn: (out) => {
      assert.equal(out.length, 3);
      assert.deepEqual(out.map((doc) => doc.reminderId), ["rmd_11111111", "rmd_22222222", "rmd_33333333"]);
    },
  });
  add({
    scenario: "store-reminder-done",
    fixture: "wal-real-store",
    pipeline: "v1-markReminderDone",
    requires: ["sqliteClient", "reminders"],
    maxBatch: 1,
    fixtureValue: { collection: reminderCollectionName, id: "rmd_11111111" },
    setup: () => makePersonalStore("reminder-done"),
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [reminderDoc("rmd_11111111")]),
    fn: (ctx) => reminders.markReminderDone({
      appData: ctx.store,
      ownerJid: "owner-store@s.whatsapp.net",
      reminderId: "rmd_11111111",
      now: fixedNow,
    }),
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.reminder.status, "done");
    },
  });
  add({
    scenario: "store-reminder-cancel",
    fixture: "wal-real-store",
    pipeline: "v1-cancelReminder",
    requires: ["sqliteClient", "reminders"],
    maxBatch: 1,
    fixtureValue: { collection: reminderCollectionName, id: "rmd_11111111" },
    setup: () => makePersonalStore("reminder-cancel"),
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [reminderDoc("rmd_11111111")]),
    fn: (ctx) => reminders.cancelReminder({
      appData: ctx.store,
      ownerJid: "owner-store@s.whatsapp.net",
      reminderId: "rmd_11111111",
      now: fixedNow,
    }),
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.reminder.status, "cancelled");
    },
  });
  add({
    scenario: "store-reminder-due",
    fixture: "wal-real-store",
    pipeline: "v1-getDueReminders",
    requires: ["sqliteClient", "reminders"],
    fixtureValue: { collection: reminderCollectionName, due: "past" },
    setup: () => makePersonalStore("reminder-due"),
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [reminderDoc("rmd_11111111", "pending", -1000)]),
    fn: (ctx) => reminders.getDueReminders({ appData: ctx.store, now: fixedNow, limit: 25 }),
    assertFn: (out) => {
      assert.equal(out.length, 1);
      assert.equal(out[0].reminderId, "rmd_11111111");
    },
  });
  add({
    scenario: "store-reminder-claim",
    fixture: "wal-real-store",
    pipeline: "v1-claimReminderForSending",
    requires: ["sqliteClient", "reminders"],
    maxBatch: 1,
    fixtureValue: { collection: reminderCollectionName, id: "rmd_11111111" },
    setup: () => makePersonalStore("reminder-claim"),
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [reminderDoc("rmd_11111111")]),
    fn: (ctx) => reminders.claimReminderForSending({ appData: ctx.store, reminderId: "rmd_11111111", now: fixedNow }),
    assertFn: (out) => {
      assert.ok(out);
      assert.equal(out.reminderId, "rmd_11111111");
      assert.equal(out.status, "sending");
    },
  });
  add({
    scenario: "store-reminder-sent",
    fixture: "wal-real-store",
    pipeline: "v1-markReminderSent",
    requires: ["sqliteClient", "reminders"],
    maxBatch: 1,
    fixtureValue: { collection: reminderCollectionName, id: "rmd_11111111" },
    setup: async () => {
      const ctx = await makePersonalStore("reminder-sent");
      ctx.reminderCollection = ctx.store.collection(reminderCollectionName);
      return ctx;
    },
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [reminderDoc("rmd_11111111")]),
    fn: async (ctx) => {
      const ok = await reminders.markReminderSent({ appData: ctx.store, reminderId: "rmd_11111111", now: fixedNow });
      const doc = ctx.reminderCollection._load().find((item) => item.reminderId === "rmd_11111111");
      return { ok, status: doc?.status, sentAt: doc?.sentAt };
    },
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.status, "sent");
      assert.ok(out.sentAt instanceof Date);
    },
  });
  add({
    scenario: "store-reminder-retry",
    fixture: "wal-real-store",
    pipeline: "v1-releaseReminderAfterSendFailure",
    requires: ["sqliteClient", "reminders"],
    maxBatch: 1,
    fixtureValue: { collection: reminderCollectionName, id: "rmd_11111111", status: "sending", attempts: 0 },
    setup: async () => {
      const ctx = await makePersonalStore("reminder-retry");
      ctx.reminderCollection = ctx.store.collection(reminderCollectionName);
      return ctx;
    },
    reset: (ctx) => resetCollection(ctx.store, reminderCollectionName, [reminderDoc("rmd_11111111", "sending")]),
    fn: async (ctx) => {
      const ok = await reminders.releaseReminderAfterSendFailure({
        appData: ctx.store,
        reminderId: "rmd_11111111",
        error: new Error("synthetic send failure"),
        now: fixedNow,
      });
      const doc = ctx.reminderCollection._load().find((item) => item.reminderId === "rmd_11111111");
      return { ok, status: doc?.status, attempts: doc?.attempts, lastError: doc?.lastError };
    },
    assertFn: (out) => {
      assert.equal(out.ok, true);
      assert.equal(out.status, "pending");
      assert.equal(out.attempts, 1);
      assert.equal(out.lastError, "synthetic send failure");
    },
  });

  return scenarios;
}

function validateScenarioDefs(scenarios) {
  const seen = new Set();
  for (const spec of scenarios) {
    for (const field of ["scenario", "fixture", "pipeline"]) {
      assert.equal(typeof spec[field], "string");
      assert.ok(spec[field].length > 0, `${field} must not be empty`);
    }
    assert.equal(typeof spec.fn, "function");
    assert.equal(typeof spec.assertFn, "function");
    if (spec.reset) assert.equal(typeof spec.reset, "function");
    const key = `${spec.scenario}|${spec.fixture}|${spec.pipeline}`;
    assert.ok(!seen.has(key), `duplicate scenario key: ${key}`);
    seen.add(key);
    assert.ok(Number.isFinite(spec.fixtureBytes) && spec.fixtureBytes >= 0);
    assert.match(spec.fixtureSha256, /^[a-f0-9]{64}$/);
  }
  const blockedSeen = new Set();
  for (const spec of BLOCKED_SCENARIOS) {
    const key = `${spec.scenario}|${spec.fixture}|${spec.pipeline}`;
    assert.ok(!blockedSeen.has(key), `duplicate blocked scenario key: ${key}`);
    blockedSeen.add(key);
    assert.ok(spec.reason.length > 0);
  }
}

function runSelfTest(scenarios) {
  const checks = [];
  const check = (name, fn) => {
    try {
      fn();
      checks.push({ name, ok: true });
    } catch (error) {
      checks.push({ name, ok: false, error: error?.message || String(error) });
    }
  };
  check("sha256 known vector", () => assert.equal(sha256Hex("abc"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"));
  check("stable stringify sorts keys", () => assert.equal(stableStringify({ b: 1, a: 2 }), '{"a":2,"b":1}'));
  check("stable stringify dates", () => assert.equal(stableStringify(new Date(0)), '{"$date":"1970-01-01T00:00:00.000Z"}'));
  check("stable stringify sets", () => assert.equal(stableStringify(new Set(["b", "a"])), '{"$set":["b","a"]}'));
  check("row schema", () => {
    const sample = { scenario: "s", fixture: "f", pipeline: "p", run: 1, time_ms: 0, bytes: 0, runtime: "node", ok: true, error: "" };
    for (const field of REQUIRED_ROW_FIELDS) assert.ok(field in sample, `missing row field ${field}`);
  });
  check("network guard installed", () => assert.equal(NETWORK_STATE.installed, true));
  check("network guard has no attempts", () => assert.deepEqual(NETWORK_STATE.attempts, []));
  check("scenario definitions", () => validateScenarioDefs(scenarios));
  check("no intrinsic blocked rows", () => assert.equal(BLOCKED_SCENARIOS.length, 0));

  const failed = checks.filter((item) => !item.ok);
  if (failed.length) {
    for (const item of failed) console.error(`self-test FAIL ${item.name}: ${item.error}`);
    process.exit(1);
  }
  console.log(`self-test PASS (${checks.length} checks, ${scenarios.length} scenarios, ${BLOCKED_SCENARIOS.length} blocked rows)`);
}

async function warmup(spec, ctx, args) {
  const deadline = performance.now() + args.warmupMs;
  let n = 0;
  while (n < args.maxWarmupIterations && performance.now() < deadline) {
    // Mutating store scenarios must warm a fresh fixture each time; otherwise
    // the warmup itself exhausts caps or changes the state being measured.
    if (spec.reset) await spec.reset(ctx);
    await spec.fn(ctx);
    n += 1;
  }
}

async function calibrate(spec, ctx, args) {
  const target = spec.targetBatchMs ?? args.batchMs;
  const maxBatch = spec.maxBatch ?? args.maxBatch;
  let batch = 1;
  let last;
  for (;;) {
    if (spec.reset) await spec.reset(ctx);
    const started = performance.now();
    for (let i = 0; i < batch; i += 1) last = await spec.fn(ctx);
    const elapsed = performance.now() - started;
    if (elapsed >= target || batch >= maxBatch) return { batch, last };
    batch = Math.min(maxBatch, batch * 2);
  }
}

async function runScenario(spec, args, context, emit) {
  if (!spec.requires.every((key) => context.status[key] === "")) {
    const reason = spec.requires.map((key) => `${key}: ${context.status[key] || "unavailable"}`).join("; ");
    await emitSkipped(spec, `blocked: ${reason}`, context);
    return { measured: 0, failed: 0, skipped: 1 };
  }
  let ctx;
  try {
    ctx = await spec.setup();
    // Durable preflight assertion on a freshly reset fixture. This is a
    // correctness smoke check only; it is never measured as performance.
    if (spec.reset) {
      await spec.reset(ctx);
      const smoke = await spec.fn(ctx);
      spec.assertFn(smoke, ctx);
    }
    await warmup(spec, ctx, args);
    const calibration = await calibrate(spec, ctx, args);
    let measured = 0;
    let failed = 0;
    for (let run = 1; run <= args.runs; run += 1) {
      if (spec.reset) await spec.reset(ctx);
      const started = performance.now();
      let last;
      for (let i = 0; i < calibration.batch; i += 1) last = await spec.fn(ctx);
      const elapsed = performance.now() - started;
      const row = baseRow(spec, context);
      row.run = run;
      row.iterations = calibration.batch;
      row.op_count = spec.opCount;
      row.ops = calibration.batch * spec.opCount;
      row.time_ms = round(elapsed / row.ops);
      row.ns_op = round((elapsed * 1e6) / row.ops, 3);
      row.bytes = outputBytes(last);
      row.output_sha256 = outputSha(last);
      row.output_type = Array.isArray(last) ? "array" : last === null ? "null" : typeof last;
      try {
        spec.assertFn(last, ctx);
        row.ok = true;
        measured += 1;
      } catch (error) {
        row.error = error?.message || String(error);
        failed += 1;
      }
      await emit(row);
    }
    return { measured, failed, skipped: 0 };
  } catch (error) {
    for (let run = 1; run <= args.runs; run += 1) {
      const row = baseRow(spec, context);
      row.run = run;
      row.iterations = 0;
      row.time_ms = 0;
      row.bytes = 0;
      row.ok = false;
      row.error = `measurement failed: ${error?.message || String(error)}`;
      await emit(row);
    }
    return { measured: 0, failed: args.runs, skipped: 0 };
  }
}

function baseRow(spec, context) {
  return {
    host: context.host,
    runtime: "node",
    v1_head: context.v1Head,
    node_version: process.version,
    scenario: spec.scenario,
    fixture: spec.fixture,
    pipeline: spec.pipeline,
    runs: context.args.runs,
    fixture_bytes: spec.fixtureBytes,
    fixture_sha256: spec.fixtureSha256,
    ok: false,
    error: "",
  };
}

async function emitSkipped(spec, reason, context) {
  const row = baseRow(spec, context);
  row.run = 0;
  row.iterations = 0;
  row.time_ms = 0;
  row.bytes = 0;
  row.ok = false;
  row.skipped = true;
  row.error = reason;
  await context.emit(row);
}

async function emitBlockedScenario(spec, context) {
  const row = {
    host: context.host,
    runtime: "node",
    v1_head: context.v1Head,
    node_version: process.version,
    scenario: spec.scenario,
    fixture: spec.fixture,
    pipeline: spec.pipeline,
    runs: context.args.runs,
    run: 0,
    iterations: 0,
    time_ms: 0,
    bytes: 0,
    ok: false,
    skipped: true,
    error: `blocked: ${spec.reason}`,
  };
  await context.emit(row);
}

async function writeMeta(context, afterModules) {
  const changed = [];
  for (const before of context.modulesBefore) {
    const after = afterModules.find((item) => item.path === before.path);
    if (!after || !before.available || !after.available || before.sha256 !== after.sha256) {
      changed.push(before.path);
    }
  }
  const html = [];
  if (context.mods.gameCatalog) {
    for (const [name, info] of Object.entries(GAME_HTML)) {
      try {
        const entry = context.mods.gameCatalog.resolveGame(name);
        const value = context.mods.gameCatalog.buildGameHtml(name);
        html.push({ game: name, local: entry?.local || info.local || name, bytes: Buffer.byteLength(value, "utf8"), sha256: sha256Hex(value) });
      } catch (error) {
        html.push({ game: name, local: info.local || name, error: error?.message || String(error) });
      }
    }
  }
  const seenFixtures = new Set();
  const fixtures = [];
  for (const spec of context.scenarios) {
    const key = `${spec.scenario}|${spec.fixture}|${spec.pipeline}`;
    if (seenFixtures.has(key)) continue;
    seenFixtures.add(key);
    fixtures.push({
      scenario: spec.scenario,
      fixture: spec.fixture,
      pipeline: spec.pipeline,
      bytes: spec.fixtureBytes,
      sha256: spec.fixtureSha256,
    });
  }
  const meta = {
    runtime: "node",
    node_version: process.version,
    platform: process.platform,
    arch: process.arch,
    host: context.host,
    cpu_model: context.cpus[0]?.model || "",
    cpu_count: context.cpus.length,
    total_mem_bytes: os.totalmem(),
    generated_at: new Date().toISOString(),
    v1_root: context.v1Root,
    v1_head: context.v1Head,
    reviewed_hashes: context.reviewedHashesPath || "",
    runs: context.args.runs,
    only: context.args.only,
    isolation: {
      cwd: process.cwd(),
      stage_dir: context.stageDir || "",
      outside_v1_root: true,
      env_files_read: false,
      network_guard: {
        installed: NETWORK_STATE.installed,
        partial: NETWORK_STATE.partial,
        attempts: NETWORK_STATE.attempts,
      },
    },
    imports_reviewed: MODULE_SPECS.map((spec) => ({ path: spec.rel, safe: true, reason: spec.reason })).concat(
      GAME_HTML_SPECS.map((spec) => ({ path: spec.rel, safe: true, reason: "pure HTML template literal, no imports" })),
    ),
    logger_boundary: {
      mode: "stub",
      package: "@rhinzero/observability/panelLogger.js",
      staged_path: path.join(context.stageDir || "", "source", "node_modules", "@rhinzero", "observability", "panelLogger.js"),
      reason: "no real logger import; no env/fs logging or panel state; store/driver source files are REAL and hash-checked",
    },
    modules_before: context.modulesBefore,
    modules_after: afterModules,
    mutation: { changed, ok: changed.length === 0 },
    module_status: context.status,
    fixtures,
    game_html: html,
    blocked_scenarios: BLOCKED_SCENARIOS,
    measurement: {
      measured_rows: context.measurement?.measured ?? 0,
      failed_rows: context.measurement?.failed ?? 0,
      skipped_scenarios: context.measurement?.skipped ?? 0,
      ok: (context.measurement?.measured ?? 0) > 0 && (context.measurement?.failed ?? 0) === 0,
    },
    notes: [
      "time_ms and ns_op are batch means per operation, not percentiles and not live command latency.",
      "All fixtures are anonymous synthetic values; no operator media, chat, config, env, cookies, DB or session data is read.",
      "Only allowlisted pure v1 modules are imported; fetch/http/https/net/tls/dns are trapped before import.",
      "Personal persistence uses the REAL v1 SqliteDocumentStore with explicit synthetic dbPath in the isolated stage; defaultDbPath, appDataPath, and ensureInstanceData are never called.",
      "v1 profile lookups are JSON document scans through CollectionFacade; memory/WAL fixtures at 100/10000 rows are separated and are not SQL point-lookup claims.",
      "The @rhinzero/observability/panelLogger.js boundary is a staged no-op stub; the store and node:sqlite driver sources are REAL, hash-checked, and unmodified.",
      "maxDownloaderBytes uses a controlled clean YTDLP_MAX_MB fixture (unset/10/150/2000); the previous process.env value is restored after every timed batch.",
    ],
  };
  await fsp.writeFile(path.join(context.outDir, "node-local-meta.json"), `${JSON.stringify(meta, null, 2)}\n`, { flag: "wx" });
  return changed;
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  installNetworkGuard();

  if (!args.v1) {
    if (args.selfTest) {
      runSelfTest(buildScenarios({}));
      restoreNetworkGuard();
      return;
    }
    die("--v1 is required");
  }

  const v1Root = path.resolve(args.v1);
  const reviewedHashesPath = args.reviewedHashes ? path.resolve(args.reviewedHashes) : "";
  if (!(await exists(v1Root))) die(`v1 root does not exist: ${v1Root}`);

  if (args.selfTest && !args.out) {
    const stageDir = await fsp.mkdtemp(path.join(os.tmpdir(), "rhinzero-nonmedia-selftest-"));
    const reviewed = await readReviewedHashes(reviewedHashesPath);
    const { mods, status } = await loadModules(v1Root, stageDir, reviewed);
    const scenarios = buildScenarios(mods);
    runSelfTest(scenarios);
    const blocked = Object.entries(status).filter(([, reason]) => reason);
    if (blocked.length) {
      for (const [key, reason] of blocked) console.error(`module blocked ${key}: ${reason}`);
      restoreNetworkGuard();
      process.exit(1);
    }
    console.log(`module preflight PASS (${MODULE_SPECS.length} modules, ${GAME_HTML_SPECS.length} html assets, v1_head=${await readV1Head(v1Root) || "unavailable"})`);
    restoreNetworkGuard();
    return;
  }

  if (!args.out) die("--out is required");
  if (!args.reviewedHashes) {
    die("--reviewed-hashes is required: generate {modules:[{path,sha256}]} from the inspected read-only sibling first");
  }
  const outDir = path.resolve(args.out);
  assertOutSafe(v1Root, outDir);
  for (const name of ["node-v1.jsonl", "node-local.jsonl", "node-local-meta.json"]) {
    if (await exists(path.join(outDir, name))) {
      die(`refusing to overwrite existing ${name} in ${outDir}; choose a fresh isolated --out`);
    }
  }
  await fsp.mkdir(outDir, { recursive: true });
  const stageDir = await fsp.mkdtemp(path.join(outDir, "stage-"));
  process.chdir(stageDir);

  const allSpecs = MODULE_SPECS.concat(GAME_HTML_SPECS).map((spec) => ({ rel: spec.rel }));
  const modulesBefore = await hashFiles(v1Root, allSpecs);
  const reviewed = await readReviewedHashes(reviewedHashesPath);
  const { mods, status } = await loadModules(v1Root, stageDir, reviewed);
  const allScenarios = buildScenarios(mods);
  // --only accepts one substring or a comma-separated list of exact scenario
  // names, so a recovery run can target only the invalidated rows.
  const onlyTokens = args.only === "all"
    ? []
    : args.only.split(",").map((token) => token.trim()).filter(Boolean);
  const matchesOnly = (spec) => {
    const label = `${spec.scenario} ${spec.fixture} ${spec.pipeline}`;
    return onlyTokens.some((token) => label.includes(token));
  };
  const scenarios = onlyTokens.length === 0 ? allScenarios : allScenarios.filter(matchesOnly);
  const blockedScenarios = onlyTokens.length === 0 ? BLOCKED_SCENARIOS : BLOCKED_SCENARIOS.filter(matchesOnly);

  if (args.selfTest) {
    runSelfTest(scenarios);
    const blocked = Object.entries(status).filter(([, reason]) => reason);
    for (const [key, reason] of blocked) console.error(`module blocked ${key}: ${reason}`);
    restoreNetworkGuard();
    process.exit(blocked.length ? 1 : 0);
  }

  const jsonlPath = path.join(outDir, "node-local.jsonl");
  await fsp.writeFile(jsonlPath, "", { flag: "wx" });
  const emit = async (row) => {
    await fsp.appendFile(jsonlPath, `${JSON.stringify(row)}\n`);
  };

  const cpus = os.cpus();
  const context = {
    args,
    v1Root,
    outDir,
    stageDir,
    v1Head: await readV1Head(v1Root),
    host: os.hostname(),
    cpus,
    mods,
    status,
    modulesBefore,
    reviewedHashesPath,
    scenarios,
    emit,
  };

  for (const moduleSpec of MODULE_SPECS.concat(GAME_HTML_SPECS)) {
    if (!status[moduleSpec.key]) continue;
    await emitSkipped({
      scenario: "module-preflight",
      fixture: moduleSpec.rel,
      pipeline: "v1-import",
      fixtureBytes: 0,
      fixtureSha256: sha256Hex(""),
    }, `blocked: ${status[moduleSpec.key]}`, context);
  }
  for (const blocked of blockedScenarios) await emitBlockedScenario(blocked, context);

  const observed = { measured: 0, failed: 0, skipped: 0 };
  for (const spec of scenarios) {
    const result = await runScenario(spec, args, context, emit);
    observed.measured += result.measured;
    observed.failed += result.failed;
    observed.skipped += result.skipped;
  }
  context.measurement = observed;

  const modulesAfter = await hashFiles(v1Root, allSpecs);
  const changed = await writeMeta(context, modulesAfter);
  if (changed.length) {
    for (const rel of changed) {
      await emit({
        host: context.host,
        runtime: "node",
        v1_head: context.v1Head,
        node_version: process.version,
        scenario: "module-integrity",
        fixture: rel,
        pipeline: "v1-provenance",
        runs: args.runs,
        run: 0,
        iterations: 0,
        time_ms: 0,
        bytes: 0,
        ok: false,
        skipped: true,
        error: `blocked: module hash changed during benchmark: ${rel}`,
      });
    }
  }
  restoreNetworkGuard();
  const blockedModules = Object.values(status).filter(Boolean).length;
  const unexpected = observed.failed > 0 || observed.measured === 0;
  console.log(`wrote ${jsonlPath} (${scenarios.length} scenarios, ${args.runs} runs each, ${observed.measured} measured row(s), ${observed.failed} failed row(s), ${observed.skipped} skipped scenario(s)${changed.length ? `, ${changed.length} mutated module(s)` : ""}${blockedModules ? `, ${blockedModules} blocked module(s)` : ""})`);
  if (blockedModules || changed.length || unexpected) process.exitCode = 1;
}

main().catch((error) => {
  restoreNetworkGuard();
  console.error(`fatal: ${error?.stack || error}`);
  process.exit(1);
});
