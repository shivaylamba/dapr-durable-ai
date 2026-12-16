import { describe, expect, it } from 'vitest';
import { tokenizeAnswer } from './citations';

const known = (...ns: number[]) => new Set(ns);

describe('tokenizeAnswer', () => {
  it('returns one text token when there are no markers', () => {
    expect(tokenizeAnswer('Nothing was found.', known(1))).toEqual([{ kind: 'text', text: 'Nothing was found.' }]);
  });

  it('returns no tokens for an empty answer', () => {
    expect(tokenizeAnswer('', known(1))).toEqual([]);
  });

  it('splits text around a known marker', () => {
    expect(tokenizeAnswer('The ledger lives in quux [1]. It is durable.', known(1))).toEqual([
      { kind: 'text', text: 'The ledger lives in quux ' },
      { kind: 'citation', n: 1 },
      { kind: 'text', text: '. It is durable.' },
    ]);
  });

  it('handles adjacent markers and markers at both ends', () => {
    expect(tokenizeAnswer('[2]First[1][3]', known(1, 2, 3))).toEqual([
      { kind: 'citation', n: 2 },
      { kind: 'text', text: 'First' },
      { kind: 'citation', n: 1 },
      { kind: 'citation', n: 3 },
    ]);
  });

  it('keeps a marker as text when the run has no such citation', () => {
    expect(tokenizeAnswer('See [1] and [7].', known(1))).toEqual([
      { kind: 'text', text: 'See ' },
      { kind: 'citation', n: 1 },
      { kind: 'text', text: ' and [7].' },
    ]);
  });

  it('does not treat years, ranges or non-numeric brackets as citations', () => {
    const answer = 'In [2024] the list [1, 2] and [a] and [] and [1-2] stayed text.';
    expect(tokenizeAnswer(answer, known(1, 2))).toEqual([{ kind: 'text', text: answer }]);
  });

  it('repeats a citation each time its marker appears', () => {
    expect(tokenizeAnswer('A [1] B [1]', known(1))).toEqual([
      { kind: 'text', text: 'A ' },
      { kind: 'citation', n: 1 },
      { kind: 'text', text: ' B ' },
      { kind: 'citation', n: 1 },
    ]);
  });

  it('never interprets markup: angle brackets pass through as text', () => {
    expect(tokenizeAnswer('<img src=x onerror=alert(1)> [1]', known(1))).toEqual([
      { kind: 'text', text: '<img src=x onerror=alert(1)> ' },
      { kind: 'citation', n: 1 },
    ]);
  });

  it('preserves the original text exactly when tokens are joined back', () => {
    const answer = 'Line one [1].\n\nLine two [9] and [2]\n';
    const joined = tokenizeAnswer(answer, known(1, 2))
      .map((t) => (t.kind === 'text' ? t.text : `[${t.n}]`))
      .join('');
    expect(joined).toBe(answer);
  });
});
