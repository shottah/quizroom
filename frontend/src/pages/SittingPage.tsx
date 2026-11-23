import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, api, message, unwrap, type S } from "../api/client";
import { useChatAside, useSetChatPage } from "../chatContext";
import { SittingResults } from "../components/SittingResults";
import { InlineText, RichText } from "../components/RichText";
import { letter } from "../hooks";
import { clock, msLeft, reviewCounts } from "../lib/exam";
import { chooseLabel, cleanStem } from "../lib/verdict";

type Q = S["SittingQuestion"];
type Mine = { chosen: number[]; marked: boolean };

function ReviewGrid({
  qs,
  mine,
  onJump,
}: {
  qs: Q[];
  mine: Record<number, Mine>;
  onJump: (i: number) => void;
}) {
  return (
    <ul className="review-grid">
      {qs.map((q, i) => {
        const m = mine[q.position];
        const state = m.marked ? "marked" : m.chosen.length > 0 ? "answered" : "unanswered";
        return (
          <li key={q.position}>
            <button
              className={`rv ${state}`}
              onClick={() => onJump(i)}
              aria-label={`Question ${q.position}, ${state}`}
            >
              {q.position}
            </button>
          </li>
        );
      })}
    </ul>
  );
}

function SittingScreen({ sitting, fetchedAt }: { sitting: S["SittingView"]; fetchedAt: number }) {
  const qc = useQueryClient();
  const qs = sitting.questions ?? [];
  const [mine, setMine] = useState<Record<number, Mine>>(() =>
    Object.fromEntries(qs.map((q) => [q.position, { chosen: q.chosen ?? [], marked: q.marked }])),
  );
  const [at, setAt] = useState(0);
  const [reviewing, setReviewing] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, []);

  const left = msLeft(sitting.deadline, sitting.now, fetchedAt, now);

  const settle = () => void qc.invalidateQueries({ queryKey: ["sitting", sitting.id] });
  const retry = useRef<number | undefined>(undefined);
  useEffect(() => () => window.clearTimeout(retry.current), []);
  const submit = useMutation({
    mutationFn: async (auto: boolean) =>
      unwrap(await api.POST("/api/sittings/{id}/submit", { params: { path: { id: sitting.id } }, body: { auto } })),
    onSuccess: (view) => qc.setQueryData(["sitting", sitting.id], view),
    onError: (e, auto) => {
      if (e instanceof ApiError && e.status === 409) settle();
      // A failed automatic submit: once the server's save grace has passed it
      // settles an overdue sitting as a timeout on read, so read it back.
      else if (auto) retry.current = window.setTimeout(settle, 4000);
    },
  });
  const timedOut = useRef(false);
  useEffect(() => {
    if (Number.isFinite(left) && left <= 0 && !timedOut.current) {
      timedOut.current = true;
      void Promise.race([drain(), new Promise((r) => window.setTimeout(r, 3000))]).then(() => submit.mutate(true));
    }
  }, [left, submit]);

  // Saves go one at a time, so they reach the server in order; changes made
  // meanwhile wait per position, and only the latest of each is sent. A save
  // that fails is kept in `failed` so it can be retried and blocks Submit.
  const pending = useRef(new Map<number, Mine>());
  const failed = useRef(new Map<number, Mine>());
  const running = useRef<Promise<void> | null>(null);
  const [saveError, setSaveError] = useState<unknown>(null);
  const pump = (): Promise<void> => {
    if (running.current) return running.current;
    const loop = async () => {
      try {
        for (;;) {
          const next = pending.current.entries().next();
          if (next.done) break;
          const [position, v] = next.value;
          pending.current.delete(position);
          try {
            unwrap(
              await api.PUT("/api/sittings/{id}/answers/{position}", {
                params: { path: { id: sitting.id, position } },
                body: { chosen: v.chosen, marked: v.marked },
              }),
            );
            failed.current.delete(position);
            if (failed.current.size === 0) setSaveError(null);
          } catch (e) {
            if (e instanceof ApiError && e.status === 409) {
              pending.current.clear();
              failed.current.clear();
              settle();
            } else {
              failed.current.set(position, v);
              setSaveError(e);
            }
          }
        }
      } finally {
        running.current = null;
      }
    };
    running.current = loop();
    return running.current;
  };
  /** Resolves once every change made so far has been sent. */
  const drain = () => pump();
  const change = (position: number, next: Mine) => {
    setMine((m) => ({ ...m, [position]: next }));
    failed.current.delete(position);
    pending.current.set(position, next);
    void pump();
  };
  const retrySaves = () => {
    for (const [position, v] of failed.current) if (!pending.current.has(position)) pending.current.set(position, v);
    failed.current.clear();
    void pump();
  };
  const [sending, setSending] = useState(false);
  const submitNow = async () => {
    setSending(true);
    await drain();
    if (failed.current.size > 0) {
      setSending(false);
      return;
    }
    submit.mutate(false, { onSettled: () => setSending(false) });
  };

  const list = qs.map((q) => mine[q.position]);
  const counts = reviewCounts(list);
  const q = qs[at];
  const m = q ? mine[q.position] : undefined;
  const checkboxes = q?.kind === "choose";
  const full = q !== undefined && m !== undefined && checkboxes && m.chosen.length >= q.choose;
  const toggle = (id: number) => {
    if (!q || !m) return;
    const chosen = checkboxes ? (m.chosen.includes(id) ? m.chosen.filter((x) => x !== id) : [...m.chosen, id]) : [id];
    change(q.position, { ...m, chosen });
  };
  const jump = (i: number) => {
    setAt(i);
    setReviewing(false);
    setConfirming(false);
  };

  return (
    <main className="page narrow sitting">
      <header className="sitting-head">
        <span>
          {sitting.exam} · Paper {sitting.paper}
          {sitting.resit ? " · Resit" : ""}
        </span>
        <span className="sitting-clock" role="timer">
          {Number.isFinite(left) ? `${clock(left)} left` : ""}
        </span>
      </header>
      <article className="card quiz-card">
        {reviewing ? (
          <>
            <h2>Review</h2>
            <ReviewGrid qs={qs} mine={mine} onJump={jump} />
            {confirming ? (
              <div className="confirm" role="alertdialog" aria-label="Submit paper">
                <p>Submit now? {counts}. You can't change answers after this.</p>
                <div className="actions">
                  <button className="primary" disabled={sending || submit.isPending} onClick={() => void submitNow()}>
                    Submit
                  </button>
                  <button className="secondary" onClick={() => setConfirming(false)}>
                    Keep going
                  </button>
                </div>
              </div>
            ) : (
              <div className="actions">
                <button className="secondary" onClick={() => setReviewing(false)}>
                  Back to question {q?.position}
                </button>
                <button className="primary" onClick={() => setConfirming(true)}>
                  Submit paper
                </button>
              </div>
            )}
            {saveError ? (
              <p className="error">
                Some answers haven't been saved yet: {message(saveError)}{" "}
                <button className="link" onClick={retrySaves}>
                  Retry saving
                </button>
              </p>
            ) : null}
            {submit.error ? <p className="error">{message(submit.error)}</p> : null}
          </>
        ) : q && m ? (
          <>
            <header className="quiz-head">
              <span className="muted small">
                Question {q.position} of {qs.length}
              </span>
              <label className="mark-review">
                <input
                  type="checkbox"
                  checked={m.marked}
                  onChange={() => change(q.position, { ...m, marked: !m.marked })}
                />{" "}
                Mark for review
              </label>
            </header>
            <RichText text={cleanStem(q.stem, q.kind)} className="stem" />
            {q.code ? (
              <pre className="code">
                <code data-lang={q.code_lang}>{q.code}</code>
              </pre>
            ) : null}
            {checkboxes ? <p className="pill">{chooseLabel(q.choose)}</p> : null}
            <ul className={checkboxes ? "options multi" : "options"}>
              {(q.options ?? []).map((o, i) => (
                <li key={o.id}>
                  <label className={m.chosen.includes(o.id) ? "opt pick selected" : "opt pick"}>
                    <input
                      type={checkboxes ? "checkbox" : "radio"}
                      name={`option-${q.position}`}
                      checked={m.chosen.includes(o.id)}
                      disabled={full && !m.chosen.includes(o.id)}
                      onChange={() => toggle(o.id)}
                    />
                    <span className="letter">{letter(i)}</span>
                    <span className="opt-text">
                      <InlineText text={o.text} />
                    </span>
                  </label>
                </li>
              ))}
            </ul>
            {saveError ? (
              <p className="error">
                {message(saveError)}{" "}
                <button className="link" onClick={retrySaves}>
                  Retry saving
                </button>
              </p>
            ) : null}
            <div className="actions sitting-nav">
              <button className="secondary" disabled={at === 0} onClick={() => setAt(at - 1)}>
                ← Previous
              </button>
              <button className="secondary" onClick={() => setReviewing(true)}>
                Review: {counts}
              </button>
              <button className="secondary" disabled={at >= qs.length - 1} onClick={() => setAt(at + 1)}>
                Next →
              </button>
            </div>
          </>
        ) : null}
      </article>
    </main>
  );
}

export function SittingPage({ id }: { id: number }) {
  const sitting = useQuery({
    queryKey: ["sitting", id],
    queryFn: async () => unwrap(await api.GET("/api/sittings/{id}", { params: { path: { id } } })),
    refetchOnWindowFocus: false,
  });
  useSetChatPage({ page: "sitting", topic: sitting.data?.topic ?? "", question_id: 0, chosen: [] });
  useChatAside("", "Ask Claude anything. It can't see this paper's questions.");

  if (!sitting.data) {
    return (
      <main className="page narrow">
        {sitting.error ? <p className="error">{message(sitting.error)}</p> : <p className="muted">Loading…</p>}
      </main>
    );
  }
  if (sitting.data.submitted) return <SittingResults sitting={sitting.data} />;
  // A failed refetch keeps the live screen (and its unsent saves) on show.
  return (
    <>
      {sitting.error ? (
        <p className="error">
          {message(sitting.error)}{" "}
          <button className="link" onClick={() => window.location.reload()}>
            Reload
          </button>
        </p>
      ) : null}
      <SittingScreen sitting={sitting.data} fetchedAt={sitting.dataUpdatedAt} />
    </>
  );
}
