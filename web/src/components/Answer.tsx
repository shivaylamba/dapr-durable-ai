import { useMemo } from 'react';
import type { Citation } from '../api/types';
import { tokenizeAnswer } from '../lib/citations';

export function citationAnchor(runId: string, n: number): string {
  return `cite-${runId}-${n}`;
}

/**
 * The answer with its [n] markers turned into links to the sources list.
 *
 * Answer text comes from a model that has read tenant documents. It is
 * rendered as text nodes only, never as HTML.
 */
export function Answer({ runId, answer, citations }: { runId: string; answer: string; citations: Citation[] }) {
  const tokens = useMemo(() => tokenizeAnswer(answer, new Set(citations.map((c) => c.n))), [answer, citations]);
  const sources = useMemo(() => new Map(citations.map((c) => [c.n, c.source])), [citations]);

  return (
    <p className="answer" data-testid="answer">
      {tokens.map((token, index) =>
        token.kind === 'text' ? (
          <span key={index}>{tokens[index + 1]?.kind === 'citation' ? glueToMarker(token.text) : token.text}</span>
        ) : (
          <a
            key={index}
            className="cite"
            href={`#${citationAnchor(runId, token.n)}`}
            aria-label={`Source ${token.n}: ${sources.get(token.n) ?? 'unknown'}`}
            data-testid="citation-marker"
          >
            {token.n}
          </a>
        ),
      )}
    </p>
  );
}

/** Swaps the space before a marker for a no-break space, so a marker never wraps onto a line by itself. */
function glueToMarker(text: string): string {
  return text.endsWith(' ') ? `${text.slice(0, -1)}\u00A0` : text;
}

export function Sources({ runId, citations }: { runId: string; citations: Citation[] }) {
  return (
    <ol className="sources" data-testid="citations">
      {citations.map((citation) => (
        <li key={citation.n} id={citationAnchor(runId, citation.n)} className="source" tabIndex={-1} data-testid="citation">
          <span className="source-n" aria-hidden="true">
            {citation.n}
          </span>
          <div className="source-body">
            <span className="visually-hidden">Source {citation.n}: </span>
            <span className="source-name break">{citation.source || 'Unnamed document'}</span>
            {citation.snippet !== undefined && citation.snippet !== '' && (
              <blockquote className="source-snippet">{citation.snippet}</blockquote>
            )}
          </div>
        </li>
      ))}
    </ol>
  );
}
