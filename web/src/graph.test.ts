import assert from 'node:assert/strict';
import { test } from 'node:test';

import {
  KINDS,
  SCHEMA,
  connect,
  layout,
  newStep,
  parseDoc,
  problems,
  read,
  toCanvas,
  toDoc,
  write,
  type Doc,
} from './graph.ts';

const doc: Doc = {
  schema: SCHEMA,
  name: 'triage',
  variables: { tone: 'brief' },
  nodes: [
    { id: 'trigger_1', type: 'trigger', data: { label: 'Start', position: { x: 0, y: 0 } } },
    {
      id: 'branch_1',
      type: 'branch',
      data: { condition: { left: '{{input}}', operator: 'contains', right: 'urgent' }, position: { x: 280, y: 0 } },
    },
    { id: 'agent_1', type: 'agent', data: { prompt: 'Summarize {{input}}', temperature: 0.2, position: { x: 560, y: -70 } } },
    { id: 'output_1', type: 'output', data: { template: '{{agent_1.text}}', position: { x: 560, y: 70 } } },
  ],
  edges: [
    { id: 'e1', source: 'trigger_1', target: 'branch_1' },
    { id: 'e2', source: 'branch_1', target: 'agent_1', branch: 'true', label: 'urgent' },
    { id: 'e3', source: 'branch_1', target: 'output_1', branch: 'false' },
  ],
};

test('a document round-trips through the canvas unchanged', () => {
  const { nodes, edges } = toCanvas(doc);
  assert.deepEqual(toDoc(doc, nodes, edges), doc);
});

test('toCanvas moves position out of the config and keeps the kind', () => {
  const { nodes } = toCanvas(doc);
  const agent = nodes.find((n) => n.id === 'agent_1');
  assert.ok(agent);
  assert.equal(agent.type, 'step');
  assert.deepEqual(agent.position, { x: 560, y: -70 });
  assert.deepEqual(agent.data, { kind: 'agent', config: { prompt: 'Summarize {{input}}', temperature: 0.2 } });
});

test('a branch edge leaves the matching handle and shows its branch or label', () => {
  const { edges } = toCanvas(doc);
  const yes = edges.find((e) => e.id === 'e2');
  const no = edges.find((e) => e.id === 'e3');
  assert.equal(yes?.sourceHandle, 'true');
  assert.equal(yes?.label, 'urgent');
  assert.equal(no?.sourceHandle, 'false');
  assert.equal(no?.label, 'false');
  assert.deepEqual(no?.data, {});
});

test('toDoc stores the moved position, rounded, inside data', () => {
  const { nodes, edges } = toCanvas(doc);
  nodes[0] = { ...nodes[0], position: { x: 10.4, y: 20.6 } };
  const out = toDoc(doc, nodes, edges);
  assert.deepEqual(out.nodes[0].data.position, { x: 10, y: 21 });
});

test('nodes without a position are laid out in columns by depth', () => {
  const at = layout({
    schema: SCHEMA,
    nodes: [
      { id: 'a', type: 'trigger', data: {} },
      { id: 'b', type: 'agent', data: {} },
      { id: 'c', type: 'agent', data: {} },
      { id: 'd', type: 'output', data: { position: { x: 7, y: 9 } } },
    ],
    edges: [
      { source: 'a', target: 'b' },
      { source: 'a', target: 'c' },
      { source: 'b', target: 'd' },
    ],
  });
  assert.deepEqual(at.get('a'), { x: 0, y: 0 });
  assert.deepEqual(at.get('b'), { x: 280, y: 0 });
  assert.deepEqual(at.get('c'), { x: 280, y: 140 });
  assert.deepEqual(at.get('d'), { x: 7, y: 9 });
});

test('a cycle with no root still gets positions', () => {
  const at = layout({
    schema: SCHEMA,
    nodes: [
      { id: 'a', type: 'set', data: {} },
      { id: 'b', type: 'set', data: {} },
    ],
    edges: [
      { source: 'a', target: 'b' },
      { source: 'b', target: 'a' },
    ],
  });
  assert.equal(at.size, 2);
});

test('parseDoc reads an empty or foreign value as an empty canvas', () => {
  assert.deepEqual(parseDoc(undefined), { schema: SCHEMA, nodes: [], edges: [] });
  assert.deepEqual(parseDoc({}), { schema: SCHEMA, nodes: [], edges: [] });
  assert.deepEqual(parseDoc('nope'), { schema: SCHEMA, nodes: [], edges: [] });
});

test('parseDoc drops malformed nodes and edges and keeps top-level keys', () => {
  const out = parseDoc({
    schema: 'hanzo.flow/v1',
    variables: { x: 1 },
    nodes: [{ id: 'a', type: 'agent' }, { id: 1, type: 'agent' }, null, { id: 'b', type: 'set', data: [] }],
    edges: [{ source: 'a', target: 'b', branch: 'maybe' }, { source: 'a' }],
  });
  assert.deepEqual(out, {
    schema: SCHEMA,
    variables: { x: 1 },
    nodes: [
      { id: 'a', type: 'agent', data: {} },
      { id: 'b', type: 'set', data: {} },
    ],
    edges: [{ source: 'a', target: 'b' }],
  });
});

test('an edge without an id gets a stable one', () => {
  const { edges } = toCanvas(parseDoc({ nodes: [], edges: [{ source: 'a', target: 'b', branch: 'true' }] }));
  assert.equal(edges[0].id, 'a-true-b');
});

test('connect turns a branch handle into a branch edge', () => {
  assert.deepEqual(connect({ source: 'b', target: 'c', sourceHandle: 'false' }), {
    id: 'b-false-c',
    source: 'b',
    target: 'c',
    sourceHandle: 'false',
    label: 'false',
    data: {},
  });
  assert.equal(connect({ source: 'a', target: 'b', sourceHandle: null }).sourceHandle, null);
});

test('newStep takes the first free id and copies the kind defaults', () => {
  const step = newStep('agent', { x: 1, y: 2 }, ['agent_1', 'agent_3']);
  assert.equal(step.id, 'agent_2');
  assert.deepEqual(step.data, { kind: 'agent', config: { prompt: '{{input}}' } });
  step.data.config.prompt = 'changed';
  assert.equal(newStep('agent', { x: 0, y: 0 }, []).data.config.prompt, '{{input}}');
});

test('read and write address nested keys and drop emptied ones', () => {
  let c = write({}, 'condition.left', '{{input}}');
  c = write(c, 'condition.operator', 'eq');
  assert.deepEqual(c, { condition: { left: '{{input}}', operator: 'eq' } });
  assert.equal(read(c, 'condition.operator'), 'eq');
  assert.equal(read(c, 'condition.right'), undefined);
  c = write(c, 'condition.left', '');
  c = write(c, 'condition.operator', undefined);
  assert.deepEqual(c, {});
});

test('every kind the engine runs is in the catalog once', () => {
  const kinds = KINDS.map((k) => k.kind);
  assert.deepEqual(kinds, ['trigger', 'set', 'branch', 'agent', 'mcp', 'http', 'media', 'wait', 'output']);
});

test('problems reports the node and edge limits', () => {
  assert.deepEqual(problems(doc), []);
  const big: Doc = {
    schema: SCHEMA,
    nodes: Array.from({ length: 257 }, (_, i) => ({ id: `n${i}`, type: 'set', data: {} })),
    edges: Array.from({ length: 1025 }, () => ({ source: 'n0', target: 'n1' })),
  };
  assert.deepEqual(problems(big), ['257 nodes; the limit is 256.', '1025 edges; the limit is 1024.']);
});
