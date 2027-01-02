// Thin wrapper over the Honeycomb JSON API.

export class ApiError extends Error {
  constructor(message: string, public status: number) {
    super(message);
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: 'same-origin',
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(data.error ?? `HTTP ${res.status}`, res.status);
  return data as T;
}

export const get = <T>(path: string) => request<T>('GET', path);
export const post = <T>(path: string, body: unknown = {}) => request<T>('POST', path, body);
export const put = <T>(path: string, body: unknown) => request<T>('PUT', path, body);

export interface State {
  version: string;
  hasAdmin: boolean;
  authenticated: boolean;
  setupComplete: boolean;
  masLogin: boolean;
  /** The Matrix ID signed in to the user portal, if any. */
  user: string;
  portalMas: boolean;
  /** MAS has the accounts, but Honeycomb's own address isn't set, so people can't sign in here. */
  portalClosed: boolean;
  /** The portal's user is the admin's Matrix account, not linked to the admin side yet. */
  linkAdmin: boolean;
  /** Where this request reached Honeycomb from, and who it was for (admin only). */
  peer?: string;
  client?: string;
  /** Visits come through a proxy whose address isn't in the settings. */
  proxyUnknown?: boolean;
  activeJob?: Job;
}

export interface Settings {
  setupComplete: boolean;
  serverName: string;
  publicBaseUrl: string;
  adminUser?: string;
  registration: { open: boolean; requireToken: boolean };
  synapse: {
    image: string;
    hostPort: number;
    maxUploadMb: number;
    federation: boolean;
    urlPreviews: boolean;
    presence: boolean;
    scheduledSend: boolean;
    adminContact: string;
  };
  postgres: { image: string };
  /** keepPorts: ports from before stay open until someone closes them. */
  proxy: { kind: string; upstream: string; keepPorts?: boolean; trusted?: string };
  host: { uid: number; gid: number };
}

export interface Job {
  id: string;
  title: string;
  state: 'running' | 'succeeded' | 'failed';
  lines: string[] | null;
  error?: string;
}

export interface ServiceStatus {
  name: string;
  title: string;
  editable: boolean;
  exists: boolean;
  state: string;
  health: string;
  image: string;
  startedAt: string;
}

export interface CheckResult {
  ok: boolean;
  errors: string[];
  warnings: string[];
  overridden: string[];
  output?: string;
}

export interface Snapshot {
  id: string;
  time: string;
  reason: string;
}

export interface ProxyConfig {
  kind: string;
  filename: string;
  text: string;
  notes: string;
  /** The text names containers, so the proxy must be on Honeycomb's Docker network. */
  byName: boolean;
  /** Other containers on that network; null when Docker couldn't say. */
  neighbours: string[] | null;
}

export interface Check {
  name: string;
  ok: boolean;
  warn?: boolean;
  detail: string;
  fix?: string;
}

/** Polls a job until it finishes, calling onUpdate with each snapshot. */
export async function followJob(id: string, onUpdate: (j: Job) => void): Promise<Job> {
  for (;;) {
    const j = await get<Job>(`/api/jobs/${id}`);
    onUpdate(j);
    if (j.state !== 'running') return j;
    await new Promise((r) => setTimeout(r, 1500));
  }
}

/** Which simple settings map to which homeserver.yaml key, so the UI can
 * say when an Advanced override is winning over a form field. */
export const settingKeys: Record<string, string> = {
  maxUploadMb: 'max_upload_size',
  urlPreviews: 'url_preview_enabled',
  presence: 'presence.enabled',
  scheduledSend: 'max_event_delay_duration',
  adminContact: 'admin_contact',
  open: 'enable_registration',
  requireToken: 'registration_requires_token',
  federation: 'listeners',
};

export interface BridgeType {
  id: string;
  title: string;
  image: string;
  version: string;
  loginHint: string;
  note?: string;
  retired?: string;
  /** Settings the bridge can't start without. */
  setup?: { path: string; label: string; help?: string; kind: 'int' | 'text' | 'bool'; min?: number }[];
}

/** When Honeycomb last looked for new bridge versions. */
export interface VersionStatus {
  on: boolean;
  checked?: string;
  error?: string;
  hour: number;
}

export interface BridgeInstance {
  id: string;
  type: string;
  enabled: boolean;
  title: string;
  image: string;
  state: string;
  health: string;
  prefix: string;
  botUser: string;
  editable: boolean;
  pinned: boolean;
  version: string;
  versionId: string;
  newest: string;
  update: ImageUpdate['state'];
  failed: boolean;
}

export interface BridgesInfo {
  catalog: BridgeType[];
  bridges: BridgeInstance[];
  suggest: Record<string, string>;
  /** Versions to pin, newest first, by bridge type. */
  versions: Record<string, string[]>;
  checks: VersionStatus;
  adminUser: string;
  /** Whether people are told when a bridge signs them out or stops. */
  alerts: boolean;
  problems: BridgeProblem[];
}

export interface BridgeProblem {
  bridge: string;
  user: string;
  name: string;
  problem: 'disconnected' | 'needs_action' | 'signed_out';
  message?: string;
  since: string;
}

export interface Provider {
  id: string;
  enabled: boolean;
  name: string;
  brand: string;
  issuer: string;
  clientId: string;
  authMethod: string;
  scope: string;
  usernameClaim: string;
  linkExisting: boolean;
  synapseIdpId: string;
}

export interface AuthInfo {
  enabled: boolean;
  publicUrl: string;
  image: string;
  hostPort: number;
  passwords: boolean;
  providers: Provider[];
  honeycombUrl: string;
  state: string;
  health: string;
  redirectUrl: string;
  hasSecret: Record<string, boolean>;
  imported: Record<string, string[]>;
}

export interface PushInfo {
  enabled: boolean;
  image: string;
  hostPort: number;
  appId: string;
  projectId: string;
  clientEmail: string;
  hasKey: boolean;
  state: string;
  health: string;
}

export interface PushTest {
  ok: boolean;
  detail: string;
  fix?: string;
  log?: string;
}

export interface CallsInfo {
  enabled: boolean;
  publicUrl: string;
  livekitImage: string;
  authImage: string;
  hostPort: number;
  authHostPort: number;
  tcpPort: number;
  udpPort: number;
  nodeIp: string;
  localProxyIp: string;
  remotePublish: boolean;
  mediaProxy: boolean;
  livekitUrl: string;
  authServiceUrl: string;
  livekit: string;
  livekitHealth: string;
  auth: string;
  authHealth: string;
}

export interface CallsTest {
  name: string;
  ok: boolean;
  detail: string;
  fix?: string;
}

export interface ToolsInfo {
  sandbox: boolean;
  /** Whether code in the sandbox can reach sites that were allowed. */
  internet: boolean;
  /** Whether people can have a web browser on this server. */
  browser: boolean;
  search: boolean;
  /** The admin's own SearXNG. Empty when Honeycomb runs one. */
  searchUrl: string;
  /** Whether the admin wants a Windows sandbox. It may still be installing. */
  windows: boolean;
  windowsState: {
    ready: boolean;
    building: boolean;
    /** How installing goes, or why it failed. */
    detail?: string;
    name?: string;
    modules?: string[];
    /** The test domain. Missing if Windows was installed before there was one. */
    domain?: string;
    /** When Microsoft's evaluation ends. */
    until?: string;
    ended?: boolean;
  };
}

export interface ToolTest {
  ok: boolean;
  detail: string;
}

export interface MatrixUser {
  id: string;
  displayName: string;
  admin: boolean;
  deactivated: boolean;
  locked: boolean;
  createdAt: number;
  mediaBytes: number;
  mediaCount: number;
  bridges: string[];
  you: boolean;
}

export interface UserList {
  users: MatrixUser[];
  mas: boolean;
  note?: string;
}

export interface Invite {
  token: string;
  usesLeft: number | null;
  expiresAt: number | null;
  completed: number;
}

export interface ServiceUsage {
  name: string;
  title: string;
  running: boolean;
  cpuPercent: number;
  memBytes: number;
  fileBytes: number;
  dbBytes: number;
}

export interface UsageInfo {
  services: ServiceUsage[];
  mediaBytes: number;
  diskFree: number;
  diskTotal: number;
  memTotal: number;
  note?: string;
}

/** Time in milliseconds, CPU % of one core, bytes of memory, then bytes a second in, out, read and written. */
export type MonitorPoint = [number, number, number, number, number, number, number];

export interface MonitorService {
  name: string;
  /** The bridge's ID; missing for the services the bridges run on. */
  bridge?: string;
  title: string;
  status: 'ok' | 'starting' | 'down' | 'waiting' | 'restarting' | 'failed' | 'off' | 'unknown';
  detail?: string;
  restartAt?: string;
  startedAt?: string;
  restarts: number;
  crashes: number;
  points: MonitorPoint[];
}

export interface MonitorInfo {
  now: string;
  auto: boolean;
  cores: number;
  services: MonitorService[];
  events: { time: string; bridge: string; title: string; kind: 'restarted' | 'crashed' | 'failed' | 'recovered' | 'rebuilt'; text: string }[];
  alerts: boolean;
  adminUser: string;
  problems: BridgeProblem[];
}

/** Formats a byte count the way people read storage: 1.4 GB. */
export function bytes(n: number): string {
  if (!n) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  const i = Math.min(units.length - 1, Math.floor(Math.log(n) / Math.log(1000)));
  const v = n / 1000 ** i;
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
}

export interface MyBridge {
  id: string;
  title: string;
  loginHint: string;
  logins: string[];
}

export interface Device {
  id: string;
  name: string;
  lastSeen: number;
  lastIp: string;
}

export interface MyAccount {
  userId: string;
  displayName: string;
  mediaBytes: number;
  mediaCount: number;
  bridges: MyBridge[];
  devices: Device[];
  accountUrl?: string;
  canRemoveDevices: boolean;
  note?: string;
}

// --- Import -------------------------------------------------------------------

export interface OldContainer {
  id: string;
  name: string;
  image: string;
  state: string;
}

export interface ImportNote {
  key: string;
  what: string;
}

export interface ImportSource {
  container: string;
  folder: string;
  configPath: string;
  dbHost: string;
  dbPort: number;
  bridges: Record<string, { container: string; folder: string }>;
  skip: string[];
}

export interface ImportBridge {
  id: string;
  title: string;
  container?: string;
  image?: string;
  running: boolean;
  logins: number;
  dbBytes: number;
  dbInUse: number;
  dbError?: string;
  bridge: {
    type: string;
    registration: { id: string; url: string; bot: string; prefix: string };
    usernameTemplate: string;
    botUsername: string;
    database: { kind: string; host?: string; port?: number; name?: string; path?: string };
    carried: string[] | null;
    dropped: ImportNote[] | null;
    blockers: string[] | null;
    warnings: string[] | null;
  };
}

export interface ImportPlan {
  container?: string;
  image?: string;
  running: boolean;
  synapse: {
    serverName: string;
    publicBaseUrl: string;
    openRegistration: boolean;
    maxUploadMb: number;
    database: { kind: string; host?: string; port?: number; name?: string; path?: string };
    mediaPath: string;
    signingKeyPath: string;
    carried: string[] | null;
    replaced: ImportNote[] | null;
    dropped: ImportNote[] | null;
  };
  signingKey: string;
  users: number;
  admins: string[] | null;
  rooms: number;
  dbBytes: number;
  dbInUse: number;
  dbError?: string;
  dbVersion?: string;
  mediaBytes: number;
  mediaError?: string;
  bridges: ImportBridge[] | null;
  appservices: ImportNote[] | null;
  blockers: string[] | null;
  warnings: string[] | null;
  ok: boolean;
}

export interface ImportOptions {
  adminUser: string;
  stopOld: boolean;
  synapseHostPort: number;
  uid: number;
  gid: number;
  proxy: string;
  proxyAddress: string;
}

export interface BackupSettings {
  folder: string;
  schedule: 'off' | 'daily' | 'weekly';
  hour: number;
  keep: number;
  media: boolean;
  lastRun?: string;
  lastError?: string;
}

export interface BackupInfo {
  name: string;
  time: string;
  version: string;
  serverName: string;
  databases: string[] | null;
  media: boolean;
  bytes: number;
  reason: string;
  encrypted?: boolean;
}

export interface BackupsInfo {
  settings: BackupSettings;
  /** Whether new backups are encrypted. */
  password: boolean;
  folder: string;
  backups: BackupInfo[] | null;
  error: string;
}

export interface ImageUpdate {
  service: string;
  title: string;
  current: string;
  latest: string;
  state: 'current' | 'available' | 'pinned' | 'custom';
  auto: boolean;
  failed: boolean;
  currentVersion: string;
  latestVersion: string;
  enabled: boolean;
}

export interface UpdatesInfo {
  services: ImageUpdate[];
  bridges: VersionStatus;
  honeycomb: { current: string; latest?: string; url?: string; notes?: string; newer?: boolean; note?: string };
}

// --- Swarm, the assistant -------------------------------------------------------

export interface SwarmInfo {
  enabled: boolean;
  homeNetwork: boolean;
  bot: string;
  botId: string;
  /** It has been on, so its name can't change any more. */
  used: boolean;
  state: string;
  health: string;
  /** The machine's security chip keeps what opens people's assistants after it was off. */
  chip: boolean;
  chipProblem?: string;
}

// --- AI access ------------------------------------------------------------------

export interface AIInfo {
  enabled: boolean;
  publicUrl: string;
  suggestedUrl: string;
  mcpUrl: string;
  /** The Matrix address, which AI access can share. */
  sharedHost: string;
  people: number;
  keys: number;
}

export interface AIKey {
  id: string;
  name: string;
  hint: string;
  canSend: boolean;
  created: string;
  lastUsed: string | null;
  /** Assistants that signed in with this key. */
  apps: string[] | null;
  /** The key opens encrypted chats. */
  encrypted: boolean;
  /** Why encrypted chats didn't open with it last time. */
  problem?: string;
}

/** A request to another device to open encrypted chats. */
export interface AIApproval {
  state: 'waiting' | 'compare' | 'confirmed' | 'finishing' | 'done' | 'failed';
  emoji?: { symbol: string; name: string }[];
  problem?: string;
}

export interface MyAI {
  enabled: boolean;
  url: string;
  keys: AIKey[];
  connected: boolean;
  /** Some key can open encrypted chats. */
  encrypted: boolean;
  /** Older encrypted messages can be read from the key backup. */
  history: boolean;
  /** The person reset their encryption, so the chats have to be opened again. */
  outdated: boolean;
  /** The session is gone and needs Reconnect; other problems pass. */
  ended: boolean;
  problem?: string;
  approval?: AIApproval;
}

/** A bridge version for people to read: releases as they are, builds shortened. */
export const versionName = (v: string) => (v.startsWith('sha256:') ? 'build ' + v.slice(7, 15) : v);
