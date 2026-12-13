/** The selected node's form: its label and the `data` keys its kind reads. */
import { Text, YStack } from '@hanzo/gui';
import { Button } from '@hanzo/ui/primitives/Button';
import { Input } from '@hanzo/ui/primitives/Input';
import { Label } from '@hanzo/ui/primitives/Label';
import { Picker } from '@hanzo/ui/primitives/Picker';
import { Textarea } from '@hanzo/ui/primitives/Textarea';
import { useId, useState, type ChangeEvent, type ReactNode } from 'react';

import { isObject, kindOf, read, write, type Config, type Field, type Step } from './graph.ts';

type Props = { step: Step; locked: boolean; onChange: (config: Config) => void; onRemove: () => void };

export function Inspector({ step, locked, onChange, onRemove }: Props) {
  const kind = kindOf(step.data.kind);
  const config = step.data.config;
  const set = (key: string) => (value: unknown) => onChange(write(config, key, value));
  return (
    <YStack gap="$4" p="$4">
      <YStack gap="$1">
        <Text fontSize="$5" fontWeight="600">
          {kind?.label ?? step.data.kind}
        </Text>
        <Text fontSize="$2" color="$dim">
          {kind?.summary ?? 'A kind this editor has no form for. Its config is edited as JSON.'}
        </Text>
      </YStack>
      <Row label="Id" hint={`Reference its result as {{${step.id}.text}}`}>
        {(id) => <Input id={id} value={step.id} readOnly />}
      </Row>
      <Row label="Label">
        {(id) => <Input id={id} value={shown(config.label)} onChangeText={set('label')} disabled={locked} />}
      </Row>
      {kind ? (
        kind.fields.map((f) => <FieldInput key={f.key} field={f} value={read(config, f.key)} locked={locked} onChange={set(f.key)} />)
      ) : (
        <Row label="Config">
          {(id) => <JsonInput id={id} value={config} locked={locked} onChange={(v) => onChange(isObject(v) ? v : {})} />}
        </Row>
      )}
      {!locked && (
        <Button variant="outline" tone="danger" size="sm" onClick={onRemove}>
          Delete node
        </Button>
      )}
    </YStack>
  );
}

function shown(v: unknown): string {
  return typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean' ? String(v) : '';
}

function Row({ label, hint, children }: { label: string; hint?: string; children: (id: string) => ReactNode }) {
  const id = useId();
  return (
    <YStack gap="$1.5">
      <Label htmlFor={id} size="$2" height="auto" color="$dim">
        {label}
      </Label>
      {children(id)}
      {hint && (
        <Text fontSize="$1" color="$dim">
          {hint}
        </Text>
      )}
    </YStack>
  );
}

type InputProps = { field: Field; value: unknown; locked: boolean; onChange: (v: unknown) => void };

function FieldInput({ field, value, locked, onChange }: InputProps) {
  return (
    <Row label={field.label} hint={field.hint}>
      {(id) => {
        switch (field.type) {
          case 'textarea':
            return <Textarea id={id} value={shown(value)} onChangeText={onChange} rows={3} maxRows={12} disabled={locked} />;
          case 'number':
            return <NumberInput id={id} value={value} locked={locked} onChange={onChange} />;
          case 'json':
            return <JsonInput id={id} value={value} locked={locked} onChange={onChange} />;
          case 'select': {
            const current = shown(value);
            const options = field.options ?? [];
            return (
              <Picker id={id} value={current} onChange={(e: ChangeEvent<HTMLSelectElement>) => onChange(e.target.value)} disabled={locked}>
                <option value="">Default</option>
                {current && !options.includes(current) && <option value={current}>{current}</option>}
                {options.map((o) => (
                  <option key={o} value={o}>
                    {o}
                  </option>
                ))}
              </Picker>
            );
          }
          default:
            return <Input id={id} value={shown(value)} onChangeText={onChange} disabled={locked} />;
        }
      }}
    </Row>
  );
}

type DraftProps = { id: string; value: unknown; locked: boolean; onChange: (v: unknown) => void };

/** Writes a number once the text is one; blank removes the key. */
function NumberInput({ id, value, locked, onChange }: DraftProps) {
  const [draft, setDraft] = useState(shown(value));
  const bad = draft.trim() !== '' && !Number.isFinite(Number(draft));
  const edit = (v: string) => {
    setDraft(v);
    if (v.trim() === '') onChange(undefined);
    else if (Number.isFinite(Number(v))) onChange(Number(v));
  };
  return (
    <YStack gap="$1">
      <Input id={id} value={draft} onChangeText={edit} inputMode="decimal" disabled={locked} />
      {bad && (
        <Text fontSize="$1" color="$bad">
          Not a number.
        </Text>
      )}
    </YStack>
  );
}

/** Writes the object once the text parses as one; blank removes the key. */
function JsonInput({ id, value, locked, onChange }: DraftProps) {
  const [draft, setDraft] = useState(value === undefined ? '' : JSON.stringify(value, null, 2));
  const [bad, setBad] = useState<string | null>(null);
  const edit = (v: string) => {
    setDraft(v);
    if (v.trim() === '') {
      setBad(null);
      onChange(undefined);
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(v);
    } catch {
      setBad('Not valid JSON yet.');
      return;
    }
    if (!isObject(parsed)) {
      setBad('Must be a JSON object.');
      return;
    }
    setBad(null);
    onChange(parsed);
  };
  return (
    <YStack gap="$1">
      <Textarea id={id} value={draft} onChangeText={edit} rows={3} maxRows={14} fontFamily="$mono" disabled={locked} />
      {bad && (
        <Text fontSize="$1" color="$bad">
          {bad}
        </Text>
      )}
    </YStack>
  );
}
