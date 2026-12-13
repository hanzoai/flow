/**
 * The hanzo.flow/v1 graph document, its node kinds, and its xyflow canvas form.
 *
 * The document is what /v1/flow stores and runs: each node carries its kind in
 * `type` and its config, `label` and `position` in `data`. The canvas holds the
 * same graph as xyflow nodes (type `step`, data `{kind, config}`) and edges.
 * `toCanvas` and `toDoc` are inverses, so a saved layout round-trips through
 * the API in `data.position`.
 */
import type { Edge, Node } from '@xyflow/react';

export const SCHEMA = 'hanzo.flow/v1';
export const MAX_NODES = 256;
export const MAX_EDGES = 1024;

export type Point = { x: number; y: number };
export type Config = Record<string, unknown>;
export type Branch = 'true' | 'false';
export type DocNode = { id: string; type: string; data: Config };
export type DocEdge = { id?: string; source: string; target: string; branch?: Branch; label?: string };
export type Doc = { schema: string; name?: string; variables?: Config; nodes: DocNode[]; edges: DocEdge[] };

export type StepData = { kind: string; config: Config };
export type Step = Node<StepData, 'step'>;
export type Link = Edge<{ label?: string }>;

export type FieldType = 'text' | 'textarea' | 'number' | 'json' | 'select';
export type Field = { key: string; label: string; type: FieldType; options?: readonly string[]; hint?: string };
export type Kind = { kind: string; label: string; summary: string; fields: readonly Field[]; defaults: Config };

export const OPERATORS = ['eq', 'neq', 'contains', 'not_contains', 'truthy', 'falsy', 'gt', 'lt'] as const;

/** The node kinds the engine runs, with the `data` keys each one reads. Dotted keys address nested objects. */
export const KINDS: readonly Kind[] = [
  {
    kind: 'trigger',
    label: 'Trigger',
    summary: 'Entry point. Receives the run input.',
    defaults: {},
    fields: [
      { key: 'payload', label: 'Payload', type: 'textarea', hint: 'Optional. Template for the input.' },
      { key: 'defaults', label: 'Defaults', type: 'json', hint: 'Optional JSON object.' },
    ],
  },
  {
    kind: 'set',
    label: 'Set',
    summary: 'Assign named values.',
    defaults: {},
    fields: [{ key: 'assignments', label: 'Assignments', type: 'json', hint: '{"name": "{{input}}"}' }],
  },
  {
    kind: 'branch',
    label: 'Branch',
    summary: 'Route to the true or false edge.',
    defaults: { condition: { left: '{{input}}', operator: 'truthy' } },
    fields: [
      { key: 'condition.left', label: 'Left', type: 'text' },
      { key: 'condition.operator', label: 'Operator', type: 'select', options: OPERATORS },
      { key: 'condition.right', label: 'Right', type: 'text' },
      { key: 'expression', label: 'Expression', type: 'text', hint: 'Used in place of the condition.' },
    ],
  },
  {
    kind: 'agent',
    label: 'Agent',
    summary: 'Call a model.',
    defaults: { prompt: '{{input}}' },
    fields: [
      { key: 'prompt', label: 'Prompt', type: 'textarea', hint: 'Required.' },
      { key: 'system', label: 'System', type: 'textarea' },
      { key: 'model', label: 'Model', type: 'text', hint: 'Blank uses the gateway default.' },
      { key: 'temperature', label: 'Temperature', type: 'number' },
      { key: 'max_tokens', label: 'Max tokens', type: 'number' },
      { key: 'response_format', label: 'Response format', type: 'select', options: ['text', 'json'] },
    ],
  },
  {
    kind: 'mcp',
    label: 'MCP tool',
    summary: 'Call a tool on an MCP server.',
    defaults: {},
    fields: [
      { key: 'tool', label: 'Tool', type: 'text' },
      { key: 'endpoint', label: 'Endpoint', type: 'text', hint: 'Server URL.' },
      { key: 'args', label: 'Arguments', type: 'json' },
    ],
  },
  {
    kind: 'http',
    label: 'HTTP',
    summary: 'Make an HTTP request.',
    defaults: { method: 'GET' },
    fields: [
      { key: 'url', label: 'URL', type: 'text' },
      { key: 'method', label: 'Method', type: 'select', options: ['GET', 'POST', 'PUT', 'PATCH', 'DELETE'] },
      { key: 'headers', label: 'Headers', type: 'json' },
      { key: 'body', label: 'Body', type: 'textarea' },
    ],
  },
  {
    kind: 'media',
    label: 'Media',
    summary: 'Generate an image, video, audio or speech.',
    defaults: { mode: 'image' },
    fields: [
      { key: 'prompt', label: 'Prompt', type: 'textarea' },
      { key: 'model', label: 'Model', type: 'text' },
      { key: 'mode', label: 'Mode', type: 'select', options: ['image', 'video', 'audio', 'speech'] },
      { key: 'size', label: 'Size', type: 'text', hint: 'For example 1024x1024.' },
    ],
  },
  {
    kind: 'wait',
    label: 'Wait',
    summary: 'Pause for a number of seconds.',
    defaults: { seconds: 1 },
    fields: [{ key: 'seconds', label: 'Seconds', type: 'number' }],
  },
  {
    kind: 'output',
    label: 'Output',
    summary: 'Shape the run result.',
    defaults: {},
    fields: [
      { key: 'template', label: 'Template', type: 'textarea' },
      { key: 'fields', label: 'Fields', type: 'json', hint: 'Used in place of the template.' },
    ],
  },
];

export function kindOf(kind: string): Kind | undefined {
  return KINDS.find((k) => k.kind === kind);
}

export function isObject(v: unknown): v is Config {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

/** The value at a dotted key, or undefined. */
export function read(config: Config, key: string): unknown {
  let v: unknown = config;
  for (const k of key.split('.')) v = isObject(v) ? v[k] : undefined;
  return v;
}

/** A copy of `config` with the dotted key set; '' or undefined removes it, and an emptied object goes with it. */
export function write(config: Config, key: string, value: unknown): Config {
  const [head, ...rest] = key.split('.');
  let next = value;
  if (rest.length > 0) {
    const child = config[head];
    const inner = write(isObject(child) ? child : {}, rest.join('.'), value);
    next = Object.keys(inner).length > 0 ? inner : undefined;
  }
  const out = { ...config };
  if (next === undefined || next === '') delete out[head];
  else out[head] = next;
  return out;
}

function point(v: unknown): Point | null {
  return isObject(v) && typeof v.x === 'number' && typeof v.y === 'number' ? { x: v.x, y: v.y } : null;
}

function branch(v: unknown): Branch | undefined {
  return v === 'true' || v === 'false' ? v : undefined;
}

/** The document in a workflow's `data`. Anything the API returns that is not a node or an edge is dropped. */
export function parseDoc(data: unknown): Doc {
  const raw = isObject(data) ? data : {};
  const nodes: DocNode[] = [];
  for (const n of Array.isArray(raw.nodes) ? raw.nodes : []) {
    if (isObject(n) && typeof n.id === 'string' && typeof n.type === 'string') {
      nodes.push({ id: n.id, type: n.type, data: isObject(n.data) ? n.data : {} });
    }
  }
  const edges: DocEdge[] = [];
  for (const e of Array.isArray(raw.edges) ? raw.edges : []) {
    if (!isObject(e) || typeof e.source !== 'string' || typeof e.target !== 'string') continue;
    const edge: DocEdge = { source: e.source, target: e.target };
    if (typeof e.id === 'string') edge.id = e.id;
    const b = branch(e.branch);
    if (b) edge.branch = b;
    if (typeof e.label === 'string') edge.label = e.label;
    edges.push(edge);
  }
  return { ...raw, schema: SCHEMA, nodes, edges };
}

const COLUMN = 280;
const ROW = 140;

/** Canvas positions: a stored `data.position` is kept; other nodes go in columns by distance from a root. */
export function layout(doc: Doc): Map<string, Point> {
  const targets = new Set(doc.edges.map((e) => e.target));
  const depth = new Map<string, number>();
  const queue = doc.nodes.filter((n) => !targets.has(n.id)).map((n) => n.id);
  for (const id of queue) depth.set(id, 0);
  for (let i = 0; i < queue.length; i++) {
    const d = depth.get(queue[i]) ?? 0;
    for (const e of doc.edges) {
      if (e.source === queue[i] && !depth.has(e.target)) {
        depth.set(e.target, d + 1);
        queue.push(e.target);
      }
    }
  }
  const rows = new Map<number, number>();
  const at = new Map<string, Point>();
  for (const n of doc.nodes) {
    const stored = point(n.data.position);
    if (stored) {
      at.set(n.id, stored);
      continue;
    }
    const col = depth.get(n.id) ?? 0;
    const row = rows.get(col) ?? 0;
    rows.set(col, row + 1);
    at.set(n.id, { x: col * COLUMN, y: row * ROW });
  }
  return at;
}

function edgeId(source: string, target: string, b?: Branch): string {
  return b ? `${source}-${b}-${target}` : `${source}-${target}`;
}

/** A canvas edge for a document edge. A branch edge leaves its node's `true` or `false` handle. */
export function link(e: DocEdge): Link {
  return {
    id: e.id ?? edgeId(e.source, e.target, e.branch),
    source: e.source,
    target: e.target,
    sourceHandle: e.branch ?? null,
    label: e.label ?? e.branch,
    data: e.label === undefined ? {} : { label: e.label },
  };
}

/** The canvas edge for a connection drawn by the user. */
export function connect(c: { source: string; target: string; sourceHandle?: string | null }): Link {
  return link({ source: c.source, target: c.target, branch: branch(c.sourceHandle) });
}

export function toCanvas(doc: Doc): { nodes: Step[]; edges: Link[] } {
  const at = layout(doc);
  const nodes = doc.nodes.map((n): Step => {
    const config = { ...n.data };
    delete config.position;
    return { id: n.id, type: 'step', position: at.get(n.id) ?? { x: 0, y: 0 }, data: { kind: n.type, config } };
  });
  return { nodes, edges: doc.edges.map(link) };
}

/** The document for the canvas. Top-level keys of `base` (name, variables) are kept. */
export function toDoc(base: Doc, nodes: readonly Step[], edges: readonly Link[]): Doc {
  return {
    ...base,
    schema: SCHEMA,
    nodes: nodes.map((n) => ({
      id: n.id,
      type: n.data.kind,
      data: { ...n.data.config, position: { x: Math.round(n.position.x), y: Math.round(n.position.y) } },
    })),
    edges: edges.map((e) => {
      const out: DocEdge = { id: e.id, source: e.source, target: e.target };
      const b = branch(e.sourceHandle);
      if (b) out.branch = b;
      if (e.data?.label !== undefined) out.label = e.data.label;
      return out;
    }),
  };
}

/** A new node of `kind` at `position`, with the kind's defaults and the first free id `<kind>_<n>`. */
export function newStep(kind: string, position: Point, taken: Iterable<string>): Step {
  const used = new Set(taken);
  let n = 1;
  while (used.has(`${kind}_${n}`)) n++;
  const defaults = kindOf(kind)?.defaults ?? {};
  return { id: `${kind}_${n}`, type: 'step', position, data: { kind, config: structuredClone(defaults) } };
}

/** Why the engine would refuse this document, or nothing. */
export function problems(doc: Doc): string[] {
  const out: string[] = [];
  if (doc.nodes.length > MAX_NODES) out.push(`${doc.nodes.length} nodes; the limit is ${MAX_NODES}.`);
  if (doc.edges.length > MAX_EDGES) out.push(`${doc.edges.length} edges; the limit is ${MAX_EDGES}.`);
  return out;
}
