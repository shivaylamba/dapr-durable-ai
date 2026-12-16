import { describe, expect, it } from 'vitest';
import type { Run, RunStep } from '../api/types';
import { mergeRun } from './runs';

const step = (message: string): RunStep => ({ at: '2026-12-16T15:41:34Z', kind: 'planning', message });

function run(patch: Partial<Run>): Run {
  return {
    id: 'r1',
    user_id: 'u1',
    session_id: 's1',
    question: 'q',
    status: 'queued',
    require_approval: false,
    created_at: '2026-12-16T15:41:34Z',
    updated_at: '2026-12-16T15:41:34Z',
    ...patch,
  };
}

describe('mergeRun', () => {
  it('takes a newer snapshot', () => {
    const current = run({ status: 'planning', updated_at: '2026-12-16T15:41:34.311Z', steps: [step('a')] });
    const incoming = run({ status: 'researching', updated_at: '2026-12-16T15:41:35Z', steps: [step('a'), step('b')] });
    expect(mergeRun(current, incoming)).toBe(incoming);
  });

  it('keeps the current run when an older snapshot arrives late', () => {
    const current = run({ status: 'completed', updated_at: '2026-12-16T15:41:36Z', steps: [step('a'), step('b')] });
    const incoming = run({ status: 'researching', updated_at: '2026-12-16T15:41:35Z', steps: [step('a')] });
    expect(mergeRun(current, incoming)).toBe(current);
  });

  it('compares timestamps as instants: trimmed fractional zeros do not reorder them', () => {
    // As text, "…34.46Z" sorts after "…34.467Z" because "Z" follows the digits.
    const current = run({ status: 'planning', updated_at: '2026-12-16T15:41:34.46Z', steps: [step('a')] });
    const incoming = run({ status: 'awaiting_approval', updated_at: '2026-12-16T15:41:34.467Z', steps: [step('a'), step('b')] });
    expect(mergeRun(current, incoming).status).toBe('awaiting_approval');
    expect(mergeRun(incoming, current).status).toBe('awaiting_approval');
  });

  it('handles the nanosecond precision of a freshly created run', () => {
    const created = run({ status: 'queued', updated_at: '2026-12-16T15:41:34.311283746Z', steps: [step('a')] });
    const next = run({ status: 'planning', updated_at: '2026-12-16T15:41:34.4Z', steps: [step('a'), step('b')] });
    expect(mergeRun(created, next).status).toBe('planning');
  });

  it('breaks a timestamp tie by the number of steps', () => {
    const fewer = run({ status: 'planning', steps: [step('a')] });
    const more = run({ status: 'researching', steps: [step('a'), step('b')] });
    expect(mergeRun(fewer, more).status).toBe('researching');
    expect(mergeRun(more, fewer).status).toBe('researching');
  });

  it('lets the incoming snapshot win an exact tie', () => {
    const current = run({ status: 'planning', steps: [step('a')] });
    const incoming = run({ status: 'researching', steps: [step('b')] });
    expect(mergeRun(current, incoming)).toBe(incoming);
  });

  it('keeps known steps when a list response without steps arrives', () => {
    const current = run({ status: 'researching', updated_at: '2026-12-16T15:41:35Z', steps: [step('a'), step('b')] });
    const listed = run({ status: 'completed', updated_at: '2026-12-16T15:41:36Z', answer: 'done' });
    expect(mergeRun(current, listed)).toEqual({ ...listed, steps: current.steps });
  });

  it('adds steps from an older full snapshot to a newer run that has none', () => {
    const listed = run({ status: 'completed', updated_at: '2026-12-16T15:41:36Z' });
    const full = run({ status: 'completed', updated_at: '2026-12-16T15:41:36Z', steps: [step('a')] });
    expect(mergeRun(listed, full).steps).toEqual([step('a')]);
  });
});
