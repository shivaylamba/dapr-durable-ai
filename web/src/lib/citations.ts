export type AnswerToken = { kind: 'text'; text: string } | { kind: 'citation'; n: number };

// The same pattern the agent uses to decide which passages an answer cites.
const MARKER = /\[(\d{1,3})\]/g;

/**
 * Splits an answer into plain text and citation markers.
 *
 * A marker becomes a citation token only if its number is in `known`, the set
 * of numbers present in the run's citations list. Anything else, such as
 * "[2024]" or a number the run has no source for, stays literal text so the
 * page never shows a link that leads nowhere.
 */
export function tokenizeAnswer(answer: string, known: ReadonlySet<number>): AnswerToken[] {
  const tokens: AnswerToken[] = [];
  let pending = '';
  let last = 0;
  for (const match of answer.matchAll(MARKER)) {
    const n = Number(match[1]);
    if (!known.has(n)) continue;
    pending += answer.slice(last, match.index);
    if (pending !== '') tokens.push({ kind: 'text', text: pending });
    pending = '';
    tokens.push({ kind: 'citation', n });
    last = match.index + match[0].length;
  }
  pending += answer.slice(last);
  if (pending !== '') tokens.push({ kind: 'text', text: pending });
  return tokens;
}
