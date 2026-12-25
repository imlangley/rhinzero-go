export interface Activity {
  at: number;
  command: string;
  result: 'ok' | 'failed' | 'rejected' | 'help';
  group: boolean;
  ms: number;
}

export interface LogLine {
  at: string;
  level: string;
  msg: string;
  attrs?: string;
}

export interface Attention {
  id: string;
  level: 'warn' | 'down';
  title: string;
  since?: number;
  link: string;
  label: string;
}

export interface Overview {
  level: 'ok' | 'warn' | 'down' | 'starting';
  whatsapp: string;
  since?: number;
  started: number;
  attention: Attention[];
  today: { name: string; today: number; usual: number }[];
  recent: Activity[];
}

export interface Queue {
  name: string;
  active: number;
  queued: number;
  max: number;
  saturated: boolean;
  nearCapacity: boolean;
}

export interface About {
  version: string;
  commit: string;
  go: string;
  started: number;
  schema: number;
  memory: number;
  memoryHigh: number;
  heap: number;
  diskFree: number;
  diskTotal: number;
  rhinai: boolean;
  rhinapi: boolean;
  checks: { name: string; status: string; message?: string }[];
}

export interface AuditEntry {
  id: number;
  at: number;
  origin: string;
  action: string;
  target?: string;
  targetId?: string;
  link?: 'user' | 'grup';
  changes?: string[];
  before?: string;
  after?: string;
  result: string;
}

export interface PanelSession {
  id: string;
  device: string;
  created: number;
  lastSeen: number;
  current: boolean;
}

export interface User {
  id: string;
  name: string;
  number: string;
  plan: string;
  credits: number;
  remaining: number;
  limit: number;
  unlimited: boolean;
  affinity: string;
  owner: boolean;
  lastSeen: number;
  bannedUntil: number;
}

export interface UserDetail extends User {
  xp: number;
  affinityOverride: string;
  tier: string;
  windowReset: number;
  planEnds: number;
  bonus: number;
  note: string;
  commands: number;
  aiUses: number;
  created: number;
  personal: { facts: number; pending: number; failed: number; reminders: number };
  spending: Spending[];
}

export interface Spending {
  command: string;
  runs: number;
  credits: number;
}

export interface Transaction {
  cursor: number;
  at: number;
  userId: string;
  name: string;
  number: string;
  command: string;
  cost: number;
  refunded: number;
  status: 'reserved' | 'committed' | 'refunded' | 'expired';
  reason: string;
}

export interface Pricing {
  plans: { Key: string; Name: string; CreditLimit: number; Price: number; Unlimited: boolean; changed: boolean }[];
  topups: { Key: string; Name: string; Price: number; Credit: number; changed: boolean }[];
  commands: { name: string; cost: number; fixed: boolean; changed: boolean }[];
}

export interface Setting {
  key: string;
  group: string;
  label: string;
  hint?: string;
  kind: 'toggle' | 'choice' | 'number' | 'text';
  value: string;
  choices?: { value: string; label: string }[];
  min?: number;
  max?: number;
  default?: string;
  restart?: boolean;
}

export interface BotLabel {
  mode: string;
  inherited: boolean;
  text: string;
  shown: string;
  expiresAt: number;
}

export interface Settings {
  version: number;
  settings: Setting[];
  owners: { id: string; number: string; fromServer: boolean }[];
  offline: { on: boolean; reason: string; since: number };
  about?: BotLabel;
}

export interface Command {
  name: string;
  aliases?: string[];
  category: string;
  about: string;
  cost: number;
  who: 'all' | 'admin' | 'owner';
  where?: 'group' | 'private';
  off?: { reason: string; expiresAt: number; forOwner: boolean };
  runs: number;
  failed: number;
  averageMs: number;
}

export interface AiInfo {
  models: { role: string; model: string }[];
  tools: { name: string; status: string; ms: number; at: string }[];
  usage: { day: string; name: string; count: number; totalMs: number }[];
  guards: string[];
  configured: boolean;
}

export interface AiChat {
  id: string;
  name: string;
  detail: string;
  messages: number;
  tokens: number;
  lastAt: number;
  summarised: boolean;
}

export interface Group {
  id: string;
  name: string;
  members: number;
  botAdmin: boolean;
  messages: number;
  ai: boolean;
  antilink: 'off' | 'on' | 'kick';
  on: string[];
}

export interface GroupFeature {
  key: string;
  label: string;
  hint: string;
  on: boolean;
  moderation: boolean;
}

export interface GroupInfo extends Group {
  description: string;
  created: number;
  closed: boolean;
  admins: number;
  live: boolean;
  features: GroupFeature[];
  links: string[];
  badwords: string[];
  commands: string[];
  welcome: { type: string; text: string };
  leave: { type: string; text: string };
  label: BotLabel | null;
  schedules: Schedule[];
  days: { day: string; messages: number; members: number }[];
  hours: number[];
  hourDays: number;
  top: Member[];
}

export interface Schedule {
  id: string;
  action: 'open' | 'close' | 'none';
  kind: 'daily' | 'weekly' | 'once';
  time: string;
  zone: string;
  message: string;
  nextAt: number;
  error: boolean;
  paused: boolean;
}

export interface Member {
  id: string;
  name: string;
  number: string;
  admin: boolean;
  self: boolean;
  owner: boolean;
  messages: number;
  lastSeen: number;
  warnings: number;
  blacklisted: boolean;
  gone: boolean;
}

export interface Sticker {
  hash: string;
  sound: string;
  animated: boolean;
  legacy: boolean;
  off: boolean;
  locked: boolean;
  bytes: number;
  addedAt: number;
}

export interface Stickers {
  items: Sticker[];
  total: number;
  pageSize: number;
  counts: Record<string, number>;
  bytes: number;
  name: string;
  publisher: string;
}

export interface Answer {
  id: string;
  chat: string;
  trigger: string;
  kind: string;
  text: string;
  at: number;
}

export interface BotMenu {
  media: '' | 'image' | 'video';
  mediaBytes: number;
  contacts: { id: string; name: string; number: string }[];
  groupLinks: string[];
  voices: string[];
  ownVoices: boolean;
  voice: string;
}

export interface StoredItem {
  name: string;
  bytes: number;
  at: number;
}

export interface Storage {
  at: number;
  free: number;
  total: number;
  areas: { id: string; label: string; hint: string; bytes: number; files: number; cleanable: boolean; known: boolean; closed: boolean }[];
}

export interface Downloads {
  days: number;
  sites: { day: string; name: string; count: number; failed: number; totalMs: number }[];
  tools: { name: string; changed: number }[];
  cookies: { name: string; exists: boolean; rows: number; changed: number }[];
}

export interface EnvSetting {
  name: string;
  group: string;
  hidden: boolean;
  set: boolean;
  value?: string;
  /** Set when the panel may change it: options, a number range, or else a model name. */
  rule?: { options?: string[]; min?: number; max?: number };
  fromFile?: string;
  own?: string;
  waiting?: boolean;
}

export interface BroadcastRun {
  id: string;
  origin: string;
  mode: 'chat' | 'status';
  kind: string;
  status: 'running' | 'done' | 'stopped' | 'interrupted';
  total: number;
  sent: number;
  failed: number;
  unknown: number;
  createdAt: number;
  finishedAt: number;
  targets?: { id: string; name: string; status: 'pending' | 'sending' | 'sent' | 'failed' | 'unknown' }[];
}

export interface Broadcasts {
  runs: BroadcastRun[];
  used: number;
  limit: number;
  running: string[];
}

export interface WhatsApp {
  state: string;
  number: string;
  changes: { at: number; state: string }[];
  code: string;
  qr: boolean;
  /** The bot is not linked to a phone yet. */
  waiting: boolean;
  /** Messages the phone sent after linking, since the bot started. */
  history: number;
}

/** How one item of a change to many went. */
export interface Result {
  id: string;
  name: string;
  ok: boolean;
  error?: string;
}

export interface BroadcastPlan {
  id: string;
  name: string;
  status: 'draft' | 'scheduled' | 'sending' | 'sent' | 'missed' | 'failed';
  groupStatus: boolean;
  text: string;
  mime: string;
  targets: { id: string; name: string }[];
  sendAt: number;
  runId: string;
  problem: string;
  at: number;
}

export interface TargetList {
  id: string;
  name: string;
  targets: { id: string; name: string }[];
}

export interface ReportLine {
  id?: string;
  name: string;
  runs: number;
  failed: number;
  averageMs?: number;
  credits: number;
}

export interface Report {
  days: { day: string; commands: number; failed: number; credits: number; chats: number }[];
  commands: ReportLine[];
  users: ReportLine[];
  groups: ReportLine[];
  sites: ReportLine[];
  plans: { name: string; users: number; price: number }[];
}

export interface Agenda {
  schedules: (Schedule & { groupId: string; group: string })[];
  reminders: { id: string; userId: string; name: string; chat: string; due: number; left: number; series: boolean }[];
  reminderTotal: number;
}

export interface Health {
  samples: { at: number; memory: number; diskFree: number; waiting: number; online: boolean }[];
  stepMs: number;
  services: { name: string; set: boolean; state: 'ok' | 'failing' | 'quiet'; today: number; failed: number; averageMs: number }[];
  memory: number;
  memoryHigh: number;
  diskFree: number;
  diskTotal: number;
}

export interface RecentChat {
  id: string;
  name: string;
  detail: string;
  group: boolean;
  unread: number;
  at: number;
  last: ChatLine;
}

export interface Inbox {
  list: RecentChat[];
  more: boolean;
  /** How long messages are kept, 0 for ever. */
  days: number;
}

export interface ChatLine {
  id: string;
  seq: number;
  from: string;
  mine: boolean;
  kind: string;
  text: string;
  quote?: string;
  reply?: ChatLine;
  media?: boolean;
  at: number;
}

export interface Conversation {
  name: string;
  detail: string;
  group: boolean;
  messages: ChatLine[];
  more: boolean;
}
