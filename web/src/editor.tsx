/**
 * `/w/{id}`: the workflow editor. A palette of node kinds, the xyflow canvas,
 * the selected node's inspector, a top bar (name, Lock, Save) and a dock that
 * runs the saved workflow and lists its runs.
 */
import { Text, XStack, YStack } from '@hanzo/gui';
import { Badge } from '@hanzo/ui/primitives/Badge';
import { Button } from '@hanzo/ui/primitives/Button';
import { Input } from '@hanzo/ui/primitives/Input';
import { Label } from '@hanzo/ui/primitives/Label';
import { Spinner } from '@hanzo/ui/primitives/Spinner';
import { Switch } from '@hanzo/ui/primitives/Switch';
import { Tabs } from '@hanzo/ui/primitives/Tabs';
import { TabsContent } from '@hanzo/ui/primitives/TabsContent';
import { TabsList } from '@hanzo/ui/primitives/TabsList';
import { TabsTrigger } from '@hanzo/ui/primitives/TabsTrigger';
import {
  Background,
  Controls,
  Handle,
  Position,
  ReactFlow,
  ReactFlowProvider,
  addEdge,
  useEdgesState,
  useNodesState,
  useReactFlow,
  type Connection,
  type NodeProps,
} from '@xyflow/react';
import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from 'react';

import { describe, type Run, type Workflow } from './api.ts';
import {
  KINDS,
  MAX_NODES,
  connect,
  kindOf,
  newStep,
  parseDoc,
  problems,
  toCanvas,
  toDoc,
  type Config,
  type Link as Edge,
  type Point,
  type Step,
} from './graph.ts';
import { flow } from './iam.ts';
import { Inspector } from './inspector.tsx';
import { Link, useLeaveGuard } from './route.tsx';
import { History, Runner } from './runs.tsx';

/** The drag payload type for a node kind dragged from the palette. */
const KIND_MIME = 'application/x-hanzo-flow-kind';

type Scheme = 'dark' | 'light';

export function Editor({ id, scheme }: { id: string; scheme: Scheme }) {
  const [workflow, setWorkflow] = useState<Workflow | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    flow.get(id).then(
      (w) => live && setWorkflow(w),
      (e: unknown) => live && setError(describe(e)),
    );
    return () => {
      live = false;
    };
  }, [id]);

  if (error) {
    return (
      <YStack p="$6" gap="$3">
        <Text color="$bad">{error}</Text>
        <Link to="/">Back to workflows</Link>
      </YStack>
    );
  }
  if (!workflow) {
    return (
      <XStack p="$6" gap="$2" items="center">
        <Spinner size={16} />
        <Text color="$dim">Loading workflow</Text>
      </XStack>
    );
  }
  return (
    <ReactFlowProvider>
      <Board workflow={workflow} scheme={scheme} />
    </ReactFlowProvider>
  );
}

function Board({ workflow, scheme }: { workflow: Workflow; scheme: Scheme }) {
  const base = useMemo(() => parseDoc(workflow.data), [workflow]);
  const initial = useMemo(() => toCanvas(base), [base]);
  const [nodes, setNodes, onNodesChange] = useNodesState<Step>(initial.nodes);
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>(initial.edges);
  const [name, setName] = useState(workflow.name);
  const [locked, setLocked] = useState(workflow.locked);
  const [busy, setBusy] = useState<'save' | 'lock' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [tab, setTab] = useState('run');
  const [runs, setRuns] = useState(0);
  const pane = useRef<HTMLDivElement>(null);
  const { screenToFlowPosition, deleteElements } = useReactFlow<Step, Edge>();

  // What would be saved now, and what the server holds: they differ while there are unsaved changes.
  const doc = useMemo(() => toDoc(base, nodes, edges), [base, nodes, edges]);
  const current = JSON.stringify([name, doc]);
  const [saved, setSaved] = useState(current);
  const dirty = current !== saved;
  const blocked = problems(doc);
  useLeaveGuard(dirty, 'Leave without saving your changes?');

  const selected = nodes.filter((n) => n.selected);
  const step = selected.length === 1 ? selected[0] : null;

  const save = async (): Promise<boolean> => {
    if (blocked.length > 0) {
      setError(blocked.join(' '));
      return false;
    }
    setBusy('save');
    setError(null);
    try {
      const w = await flow.update(workflow.id, { name: name.trim() || workflow.name, data: doc });
      setName(w.name);
      setSaved(JSON.stringify([w.name, doc]));
      return true;
    } catch (e) {
      setError(describe(e));
      return false;
    } finally {
      setBusy(null);
    }
  };

  const lock = async (on: boolean) => {
    if (on && dirty && !(await save())) return;
    setBusy('lock');
    setError(null);
    try {
      setLocked((await flow.update(workflow.id, { locked: on })).locked);
    } catch (e) {
      setError(describe(e));
    } finally {
      setBusy(null);
    }
  };

  // A run executes the stored workflow, so unsaved edits are saved first.
  const start = async (input: string): Promise<Run> => {
    if (dirty && !locked && !(await save())) throw new Error('The workflow could not be saved, so it was not run.');
    try {
      return await flow.run(workflow.id, input, crypto.randomUUID());
    } finally {
      setRuns((n) => n + 1);
    }
  };

  // A clicked kind lands right of the selected node, else mid-view, stepping down past any node already there.
  const add = (kind: string, at?: Point) => {
    const r = pane.current?.getBoundingClientRect();
    const start = step
      ? { x: step.position.x + 260, y: step.position.y }
      : r
        ? screenToFlowPosition({ x: r.left + r.width / 2 - 90, y: r.top + r.height / 2 - 30 })
        : { x: 0, y: 0 };
    const free = (q: Point) => !nodes.some((n) => Math.abs(n.position.x - q.x) < 60 && Math.abs(n.position.y - q.y) < 60);
    let position = at ?? start;
    while (!at && !free(position)) position = { x: position.x, y: position.y + 100 };
    const next = newStep(kind, position, nodes.map((n) => n.id));
    setNodes((ns) => [...ns.map((n) => ({ ...n, selected: false })), { ...next, selected: true }]);
  };

  const drop = (e: DragEvent<HTMLDivElement>) => {
    const kind = e.dataTransfer.getData(KIND_MIME);
    if (!kindOf(kind) || locked || nodes.length >= MAX_NODES) return;
    e.preventDefault();
    add(kind, screenToFlowPosition({ x: e.clientX, y: e.clientY }));
  };

  const over = (e: DragEvent<HTMLDivElement>) => {
    if (!e.dataTransfer.types.includes(KIND_MIME)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'copy';
  };

  const onConnect = useCallback((c: Connection) => setEdges((es) => addEdge(connect(c), es)), [setEdges]);

  const configure = (id: string, config: Config) =>
    setNodes((ns) => ns.map((n) => (n.id === id ? { ...n, data: { ...n.data, config } } : n)));

  return (
    <YStack flex={1} minH={0}>
      <XStack px="$4" py="$2" gap="$3" items="center" flexWrap="wrap" borderBottomWidth={1} borderColor="$edge">
        <Link to="/" className="crumb">
          Workflows
        </Link>
        <Text color="$dim">/</Text>
        <Input value={name} onChangeText={setName} disabled={locked} aria-label="Workflow name" size="sm" width={260} />
        {dirty && (
          <Text fontSize="$2" color="$dim">
            Unsaved changes
          </Text>
        )}
        <XStack flex={1} />
        {error && (
          <Text fontSize="$2" color="$bad" maxW={420}>
            {error}
          </Text>
        )}
        <XStack gap="$2" items="center">
          <Switch id="locked" checked={locked} disabled={busy !== null} onCheckedChange={(on: boolean) => void lock(on)} />
          <Label htmlFor="locked" size="$2" height="auto">
            Locked
          </Label>
        </XStack>
        <Button
          variant="primary"
          size="sm"
          disabled={locked || !dirty || blocked.length > 0 || busy !== null}
          isLoading={busy === 'save'}
          onClick={() => void save()}
        >
          Save
        </Button>
      </XStack>

      <XStack flex={1} minH={0}>
        <Palette disabled={locked || nodes.length >= MAX_NODES} onAdd={add} />
        <div ref={pane} className="canvas" onDrop={drop} onDragOver={over}>
          <ReactFlow<Step, Edge>
            nodes={nodes}
            edges={edges}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            onConnect={onConnect}
            isValidConnection={(c) => c.source !== c.target}
            nodeTypes={nodeTypes}
            colorMode={scheme}
            nodesDraggable={!locked}
            nodesConnectable={!locked}
            deleteKeyCode={locked ? null : ['Backspace', 'Delete']}
            fitView
            fitViewOptions={{ maxZoom: 1 }}
          >
            <Background />
            <Controls showInteractive={false} />
          </ReactFlow>
        </div>
        <YStack key={step?.id ?? ''} width={320} borderLeftWidth={1} borderColor="$edge" overflow="scroll">
          {step ? (
            <Inspector
              step={step}
              locked={locked}
              onChange={(config) => configure(step.id, config)}
              onRemove={() => void deleteElements({ nodes: [{ id: step.id }] })}
            />
          ) : (
            <Text p="$4" color="$dim">
              Select a node to edit it. Click a kind on the left to add it, or drag it onto the canvas.
            </Text>
          )}
        </YStack>
      </XStack>

      <YStack height={300} borderTopWidth={1} borderColor="$edge">
        <Tabs value={tab} onValueChange={setTab} variant="line" flex={1} minH={0}>
          <TabsList>
            <TabsTrigger value="run" size="sm">
              Run
            </TabsTrigger>
            <TabsTrigger value="runs" size="sm">
              Runs
            </TabsTrigger>
          </TabsList>
          <TabsContent value="run" flex={1} minH={0}>
            <Runner start={start} disabled={busy !== null || nodes.length === 0} />
          </TabsContent>
          <TabsContent value="runs" flex={1} minH={0} overflow="scroll" p="$3">
            <History id={workflow.id} version={runs} />
          </TabsContent>
        </Tabs>
      </YStack>
    </YStack>
  );
}

function Palette({ disabled, onAdd }: { disabled: boolean; onAdd: (kind: string) => void }) {
  return (
    <YStack width={184} p="$3" gap="$2" borderRightWidth={1} borderColor="$edge" overflow="scroll">
      {KINDS.map((k) => (
        <button
          key={k.kind}
          type="button"
          className="kind"
          title={k.summary}
          disabled={disabled}
          draggable={!disabled}
          onClick={() => onAdd(k.kind)}
          onDragStart={(e) => {
            e.dataTransfer.setData(KIND_MIME, k.kind);
            e.dataTransfer.effectAllowed = 'copy';
          }}
        >
          <span className="kind-label">{k.label}</span>
          <span className="kind-summary">{k.summary}</span>
        </button>
      ))}
    </YStack>
  );
}

/** One node on the canvas. A trigger takes no input; a branch leaves by its true or false handle. */
function StepNode({ id, data, selected }: NodeProps<Step>) {
  const label = typeof data.config.label === 'string' && data.config.label ? data.config.label : id;
  return (
    <div className={selected ? 'step selected' : 'step'}>
      {data.kind !== 'trigger' && <Handle type="target" position={Position.Left} />}
      <div className="step-kind">{kindOf(data.kind)?.label ?? data.kind}</div>
      <div className="step-label">{label}</div>
      {data.kind === 'branch' ? (
        <>
          <Handle type="source" id="true" position={Position.Right} className="yes" />
          <span className="port yes">true</span>
          <Handle type="source" id="false" position={Position.Right} className="no" />
          <span className="port no">false</span>
        </>
      ) : (
        <Handle type="source" position={Position.Right} />
      )}
    </div>
  );
}

const nodeTypes = { step: StepNode };
