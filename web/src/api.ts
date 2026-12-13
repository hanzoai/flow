/**
 * Client for cloud's /v1/flow API at api.hanzo.ai, the one API origin; the page
 * is served from factory.hanzo.ai and the API allows that origin. `req` shapes
 * each call; `send` performs one with the caller's bearer; `client` binds the
 * two into the typed calls the screens use.
 */
export const API = 'https://api.hanzo.ai';

export type Workflow = {
  id: string;
  name: string;
  description: string;
  data: unknown;
  locked: boolean;
  created_at: number;
  updated_at: number;
};

export type Page<T> = { items: T[]; total: number; page: number; size: number; pages: number };

export type Patch = { name?: string; description?: string; data?: unknown; locked?: boolean };

export type StepResult = {
  id: string;
  kind: string;
  label: string;
  status: string;
  latencyMs: number;
  branch?: string;
  output?: unknown;
  error?: string;
};

export type Output = { node_id: string; kind: string; text: string; output?: unknown };

export type Run = {
  run_id: string;
  workflow_id: string;
  session_id: string;
  status: 'completed' | 'failed';
  engine: string;
  schema: string;
  steps: StepResult[];
  outputs: Output[];
  summary: string;
  totalLatencyMs: number;
  startedAt: string | number;
  completedAt: string | number;
};

/** One row of a workflow's run history. */
export type RunRecord = { id: string; status: string; at: number | null; latencyMs: number | null; summary: string };

export type Request = {
  method: 'GET' | 'POST' | 'PATCH' | 'DELETE';
  path: string;
  body?: unknown;
  /** Sent as Idempotency-Key. */
  key?: string;
};

const WORKFLOWS = '/v1/flow/workflows';
const RUNS = '/v1/flow/runs';

function workflow(id: string): string {
  return `${WORKFLOWS}/${encodeURIComponent(id)}`;
}

export const req = {
  list: (page = 1, size = 50): Request => ({
    method: 'GET',
    path: `${WORKFLOWS}?${new URLSearchParams({ page: String(page), size: String(size) })}`,
  }),
  create: (name: string, description = ''): Request => ({
    method: 'POST',
    path: WORKFLOWS,
    body: description ? { name, description } : { name },
  }),
  get: (id: string): Request => ({ method: 'GET', path: workflow(id) }),
  update: (id: string, patch: Patch): Request => ({ method: 'PATCH', path: workflow(id), body: patch }),
  remove: (id: string): Request => ({ method: 'DELETE', path: workflow(id) }),
  run: (id: string, input: string, key: string): Request => ({
    method: 'POST',
    path: RUNS,
    body: { workflow: id, input },
    key,
  }),
  runs: (id: string): Request => ({ method: 'GET', path: `${RUNS}?${new URLSearchParams({ workflow: id })}` }),
};

export class ApiError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

export type Deps = {
  /** The bearer, or null when signed out. */
  token: () => Promise<string | null>;
  fetch: (url: string, init: RequestInit) => Promise<Response>;
  /** Called when the API refuses the bearer (401) or there is none. */
  unauthorized: () => void;
};

export function init(r: Request, token: string): RequestInit {
  const headers: Record<string, string> = { Accept: 'application/json', Authorization: `Bearer ${token}` };
  if (r.body !== undefined) headers['Content-Type'] = 'application/json';
  if (r.key) headers['Idempotency-Key'] = r.key;
  return { method: r.method, headers, body: r.body === undefined ? undefined : JSON.stringify(r.body) };
}

/** The message an error body states: `error`, `error.message`, `message` or `detail`. */
export function reason(body: unknown): string | null {
  if (typeof body !== 'object' || body === null) return null;
  const b = body as Record<string, unknown>;
  const e = b.error;
  if (typeof e === 'string' && e) return e;
  if (typeof e === 'object' && e !== null && typeof (e as Record<string, unknown>).message === 'string') {
    return (e as Record<string, string>).message;
  }
  for (const k of ['message', 'detail']) if (typeof b[k] === 'string' && b[k]) return b[k] as string;
  return null;
}

export async function send<T>(r: Request, deps: Deps): Promise<T> {
  // Called bare: a browser fetch invoked as a method of `deps` throws "Illegal invocation".
  const { fetch, token, unauthorized } = deps;
  const bearer = await token();
  if (!bearer) {
    unauthorized();
    throw new ApiError(401, 'Signed out.');
  }
  const res = await fetch(API + r.path, init(r, bearer));
  const text = await res.text();
  let body: unknown = null;
  try {
    body = text ? JSON.parse(text) : null;
  } catch {
    body = null;
  }
  if (res.status === 401) unauthorized();
  if (!res.ok) throw new ApiError(res.status, reason(body) ?? `${res.status} ${res.statusText}`.trim());
  return body as T;
}

function text(v: unknown): string {
  return typeof v === 'string' ? v : '';
}

function num(v: unknown): number | null {
  return typeof v === 'number' && Number.isFinite(v) ? v : null;
}

/** Epoch ms from a number (ms) or an ISO string. */
function epoch(v: unknown): number | null {
  if (typeof v === 'number' && Number.isFinite(v)) return v;
  if (typeof v === 'string' && v) {
    const t = Date.parse(v);
    return Number.isNaN(t) ? null : t;
  }
  return null;
}

/** A run-history row from a stored record, whichever spelling the record uses. */
export function record(raw: unknown): RunRecord {
  const r = typeof raw === 'object' && raw !== null ? (raw as Record<string, unknown>) : {};
  return {
    id: text(r.run_id) || text(r.id),
    status: text(r.status),
    at: epoch(r.startedAt ?? r.started_at ?? r.created_at),
    latencyMs: num(r.totalLatencyMs ?? r.latencyMs ?? r.latency_ms),
    summary: text(r.summary),
  };
}

export function client(deps: Deps) {
  return {
    list: (page?: number, size?: number) => send<Page<Workflow>>(req.list(page, size), deps),
    create: (name: string, description?: string) => send<Workflow>(req.create(name, description), deps),
    get: (id: string) => send<Workflow>(req.get(id), deps),
    update: (id: string, patch: Patch) => send<Workflow>(req.update(id, patch), deps),
    remove: (id: string) => send<{ id: string; deleted: boolean }>(req.remove(id), deps),
    run: async (id: string, input: string, key: string): Promise<Run> => {
      const r = await send<Run>(req.run(id, input, key), deps);
      return { ...r, steps: r.steps ?? [], outputs: r.outputs ?? [] };
    },
    runs: async (id: string): Promise<RunRecord[]> => {
      const r = await send<{ runs?: unknown[] }>(req.runs(id), deps);
      return (Array.isArray(r?.runs) ? r.runs : []).map(record);
    },
  };
}

export type Client = ReturnType<typeof client>;

/** A sentence for any thrown value. */
export function describe(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
