/** Running a workflow and reading its run history. */
import { Text, XStack, YStack } from '@hanzo/gui';
import { Badge } from '@hanzo/ui/primitives/Badge';
import { Button } from '@hanzo/ui/primitives/Button';
import { RelativeTime } from '@hanzo/ui/primitives/RelativeTime';
import { Spinner } from '@hanzo/ui/primitives/Spinner';
import { Table } from '@hanzo/ui/primitives/Table';
import { TableBody } from '@hanzo/ui/primitives/TableBody';
import { TableCell } from '@hanzo/ui/primitives/TableCell';
import { TableHead } from '@hanzo/ui/primitives/TableHead';
import { TableHeader } from '@hanzo/ui/primitives/TableHeader';
import { TableRow } from '@hanzo/ui/primitives/TableRow';
import { Textarea } from '@hanzo/ui/primitives/Textarea';
import { useEffect, useState } from 'react';

import { describe, type Run, type RunRecord } from './api.ts';
import { flow } from './iam.ts';

function latency(ms: number | null): string {
  if (ms === null) return '—';
  return ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`;
}

function Status({ status }: { status: string }) {
  const failed = status === 'failed' || status === 'error';
  return (
    <Badge variant={failed ? 'destructive' : 'outline'} size="md">
      {status || 'unknown'}
    </Badge>
  );
}

/** Input, a Run button, and the last run's steps and outputs. `start` runs the saved workflow. */
export function Runner({ start, disabled }: { start: (input: string) => Promise<Run>; disabled: boolean }) {
  const [input, setInput] = useState('');
  const [run, setRun] = useState<Run | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const go = async () => {
    setBusy(true);
    setError(null);
    try {
      setRun(await start(input));
    } catch (e) {
      setError(describe(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <XStack flex={1} minH={0} gap="$4" p="$3">
      <YStack width={320} gap="$2">
        <Textarea value={input} onChangeText={setInput} placeholder="Input" aria-label="Run input" rows={4} maxRows={8} />
        <Button variant="primary" size="sm" isLoading={busy} disabled={disabled || busy} onClick={() => void go()}>
          Run
        </Button>
        {error && <Text color="$bad">{error}</Text>}
      </YStack>
      <YStack flex={1} minW={0} overflow="scroll" gap="$3">
        {run ? <Result run={run} /> : <Text color="$dim">Run the workflow to see each step and its output.</Text>}
      </YStack>
    </XStack>
  );
}

function Result({ run }: { run: Run }) {
  return (
    <>
      <XStack gap="$3" items="center" flexWrap="wrap">
        <Status status={run.status} />
        <Text color="$dim">{latency(run.totalLatencyMs ?? null)}</Text>
        {run.summary && <Text>{run.summary}</Text>}
      </XStack>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Step</TableHead>
            <TableHead>Kind</TableHead>
            <TableHead>Status</TableHead>
            <TableHead>Latency</TableHead>
            <TableHead>Detail</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {run.steps.map((s) => (
            <TableRow key={s.id}>
              <TableCell>{s.label || s.id}</TableCell>
              <TableCell>{s.kind}</TableCell>
              <TableCell>
                <Status status={s.status} />
              </TableCell>
              <TableCell>{latency(s.latencyMs ?? null)}</TableCell>
              <TableCell>{s.error ?? (s.branch ? `took ${s.branch}` : '')}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {run.outputs.map((o) => (
        <YStack key={o.node_id} gap="$1">
          <Text fontSize="$2" color="$dim">
            {o.node_id}
          </Text>
          <pre className="output">{o.text}</pre>
        </YStack>
      ))}
    </>
  );
}

/** The workflow's recent runs; reloads when `version` changes. */
export function History({ id, version }: { id: string; version: number }) {
  const [rows, setRows] = useState<RunRecord[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    setError(null);
    flow.runs(id).then(
      (r) => live && setRows(r),
      (e: unknown) => live && setError(describe(e)),
    );
    return () => {
      live = false;
    };
  }, [id, version]);

  if (error) return <Text color="$bad">{error}</Text>;
  if (!rows) {
    return (
      <XStack gap="$2" items="center">
        <Spinner size={16} />
        <Text color="$dim">Loading runs</Text>
      </XStack>
    );
  }
  if (rows.length === 0) return <Text color="$dim">No runs yet.</Text>;
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Run</TableHead>
          <TableHead>Status</TableHead>
          <TableHead>Started</TableHead>
          <TableHead>Latency</TableHead>
          <TableHead>Summary</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((r, i) => (
          <TableRow key={r.id || i}>
            <TableCell>
              <code>{r.id}</code>
            </TableCell>
            <TableCell>
              <Status status={r.status} />
            </TableCell>
            <TableCell>{r.at === null ? '—' : <RelativeTime date={new Date(r.at)} />}</TableCell>
            <TableCell>{latency(r.latencyMs)}</TableCell>
            <TableCell>{r.summary}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
