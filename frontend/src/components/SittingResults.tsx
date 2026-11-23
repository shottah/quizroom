import type { S } from "../api/client";
import { guideLine, scoreLine } from "../lib/exam";

/** The results of a submitted sitting. A stub: the full results page replaces this body. */
export function SittingResults({ sitting }: { sitting: S["SittingView"] }) {
  const r = sitting.results;
  return (
    <main className="page narrow">
      <article className="card">
        <h1>{sitting.exam}</h1>
        {r ? (
          <>
            <p>{scoreLine(sitting.paper, r.right, r.counted, r.used_seconds, sitting.resit)}</p>
            <p className="muted small">{guideLine(r.pass_mark, r.pass_scale)}</p>
          </>
        ) : null}
        <p>
          <a href={`#/exam/${sitting.exam_id}`}>Back to the exam</a>
        </p>
      </article>
    </main>
  );
}
