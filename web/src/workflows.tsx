/** `/`: the org's workflows — create, open, delete. */
import { Text, XStack, YStack } from '@hanzo/gui';
import { Badge } from '@hanzo/ui/primitives/Badge';
import { Button } from '@hanzo/ui/primitives/Button';
import { Input } from '@hanzo/ui/primitives/Input';
import { RelativeTime } from '@hanzo/ui/primitives/RelativeTime';
import { Spinner } from '@hanzo/ui/primitives/Spinner';
import { Table } from '@hanzo/ui/primitives/Table';
import { TableBody } from '@hanzo/ui/primitives/TableBody';
import { TableCell } from '@hanzo/ui/primitives/TableCell';
import { TableHead } from '@hanzo/ui/primitives/TableHead';
import { TableHeader } from '@hanzo/ui/primitives/TableHeader';
import { TableRow } from '@hanzo/ui/primitives/TableRow';
import { useEffect, useState } from 'react';

import { describe, type Page, type Workflow } from './api.ts';
import { flow } from './iam.ts';
import { Link, navigate } from './route.tsx';

const SIZE = 50;

export function Workflows() {
  const [page, setPage] = useState(1);
  const [reload, setReload] = useState(0);
  const [list, setList] = useState<Page<Workflow> | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [name, setName] = useState('');
  const [creating, setCreating] = useState(false);

  useEffect(() => {
    let live = true;
    flow.list(page, SIZE).then(
      (p) => {
        if (!live) return;
        if (p.items.length === 0 && page > 1) setPage(page - 1);
        else setList(p);
      },
      (e: unknown) => live && setError(describe(e)),
    );
    return () => {
      live = false;
    };
  }, [page, reload]);

  const create = async () => {
    const n = name.trim();
    if (!n || creating) return;
    setCreating(true);
    setError(null);
    try {
      const w = await flow.create(n);
      navigate(`/w/${encodeURIComponent(w.id)}`);
    } catch (e) {
      setError(describe(e));
      setCreating(false);
    }
  };

  const remove = async (w: Workflow) => {
    if (!confirm(`Delete "${w.name}"? This cannot be undone.`)) return;
    setError(null);
    try {
      await flow.remove(w.id);
      setReload((r) => r + 1);
    } catch (e) {
      setError(describe(e));
    }
  };

  return (
    <YStack flex={1} overflow="scroll">
      <YStack width="100%" maxW={1120} self="center" p="$6" gap="$5">
        <XStack items="center" justify="space-between" gap="$3" flexWrap="wrap">
          <Text fontSize="$8" fontWeight="600">
            Workflows
          </Text>
          <XStack gap="$2" items="center">
            <Input
              value={name}
              onChangeText={setName}
              onSubmitEditing={() => void create()}
              placeholder="New workflow name"
              aria-label="New workflow name"
              width={260}
            />
            <Button variant="primary" disabled={!name.trim()} isLoading={creating} onClick={() => void create()}>
              New workflow
            </Button>
          </XStack>
        </XStack>

        {error && <Text color="$bad">{error}</Text>}

        {!list && !error && (
          <XStack gap="$2" items="center">
            <Spinner size={16} />
            <Text color="$dim">Loading workflows</Text>
          </XStack>
        )}

        {list && list.items.length === 0 && <Text color="$dim">No workflows yet. Name one above to start.</Text>}

        {list && list.items.length > 0 && (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>Description</TableHead>
                <TableHead>Updated</TableHead>
                <TableHead> </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.items.map((w) => (
                <TableRow key={w.id}>
                  <TableCell>
                    <Link to={`/w/${encodeURIComponent(w.id)}`} className="name">
                      {w.name || w.id}
                    </Link>{' '}
                    {w.locked && (
                      <Badge variant="outline" size="md">
                        Locked
                      </Badge>
                    )}
                  </TableCell>
                  <TableCell>{w.description}</TableCell>
                  <TableCell>
                    <RelativeTime date={new Date(w.updated_at)} />
                  </TableCell>
                  <TableCell>
                    <Button variant="ghost" size="sm" tone="danger" onClick={() => void remove(w)}>
                      Delete
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}

        {list && list.pages > 1 && (
          <XStack gap="$3" items="center" justify="flex-end">
            <Button variant="outline" size="sm" disabled={page <= 1} onClick={() => setPage(page - 1)}>
              Previous
            </Button>
            <Text color="$dim">
              Page {list.page} of {list.pages}
            </Text>
            <Button variant="outline" size="sm" disabled={page >= list.pages} onClick={() => setPage(page + 1)}>
              Next
            </Button>
          </XStack>
        )}
      </YStack>
    </YStack>
  );
}
