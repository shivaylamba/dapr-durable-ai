import type { Run } from '../api/types';

/**
 * Combines the run on screen with a snapshot that just arrived.
 *
 * Snapshots reach the page from several requests (the event stream, a single
 * fetch, the list), so a response can arrive after a newer one. The newer
 * snapshot wins, by `updated_at`. Two details matter:
 *
 * - Timestamps are compared as instants, not as strings. The API trims
 *   trailing zeros from fractional seconds ("…:34.46Z" is later than
 *   "…:34.451Z" but sorts before it as text).
 * - Steps are append-only and list responses leave them out. On equal
 *   timestamps the snapshot with more steps is newer, and a snapshot without
 *   steps never discards steps that are already known.
 */
export function mergeRun(current: Run, incoming: Run): Run {
  const winner = isOlder(incoming, current) ? current : incoming;
  if (winner.steps !== undefined) return winner;
  const steps = current.steps ?? incoming.steps;
  return steps === undefined ? winner : { ...winner, steps };
}

function isOlder(a: Run, b: Run): boolean {
  const at = Date.parse(a.updated_at);
  const bt = Date.parse(b.updated_at);
  if (Number.isNaN(at) || Number.isNaN(bt)) return false;
  if (at !== bt) return at < bt;
  return a.steps !== undefined && b.steps !== undefined && a.steps.length < b.steps.length;
}
