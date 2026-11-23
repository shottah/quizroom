import { useEffect, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, message, unwrap, type S } from "../api/client";
import { useChat } from "../chatContext";
import { drillLabel, guideLine, scoreLine, sectionScore, voidedText } from "../lib/exam";
import { go } from "../router";
import { cleanStem, verdict } from "../lib/verdict";
import { AnsweredOptions } from "./AnsweredOptions";
import { InlineText, RichText } from "./RichText";

type Q = S["SittingQuestion"];

function Debrief({ sitting, debrief }: { sitting: S["SittingView"]; debrief: S["DebriefState"] }) {
  const { setOpen, trackJob } = useChat();
  const qc = useQueryClient();
  const request = useMutation({
    mutationFn: async () =>
      unwrap(await api.POST("/api/sittings/{id}/debrief", { params: { path: { id: sitting.id } } })),
    onSuccess: (a) => {
      trackJob(a.job_id);
      setOpen(true);
      void qc.invalidateQueries({ queryKey: ["sitting", sitting.id] });
    },
  });
  const working = debrief.status === "queued" || debrief.status === "running";
  // The chat follows the job; read the sitting again so the text appears here when it's done.
  useEffect(() => {
    if (!working) return;
    const t = window.setInterval(() => void qc.invalidateQueries({ queryKey: ["sitting", sitting.id] }), 4000);
    return () => window.clearInterval(t);
  }, [working, qc, sitting.id]);
  return (
    <section className="debrief">
      {working ? <p className="muted">Claude's debrief: writing…</p> : null}
      {debrief.status === "done" ? <RichText text={debrief.text} /> : null}
      {debrief.status === "failed" ? (
        <p className="error">
          Claude's debrief didn't finish: <InlineText text={debrief.error} />{" "}
          <button className="link" disabled={request.isPending} onClick={() => request.mutate()}>
            Retry
          </button>
        </p>
      ) : null}
      {debrief.status === "none" ? (
        <button className="secondary" disabled={request.isPending} onClick={() => request.mutate()}>
          Get Claude's debrief
        </button>
      ) : null}
      {request.error ? <p className="error">{message(request.error)}</p> : null}
    </section>
  );
}

function OpenQuestion({ q, onFlagged }: { q: Q; onFlagged: () => void }) {
  const flag = useMutation({
    mutationFn: async () => unwrap(await api.POST("/api/questions/{id}/flag", { params: { path: { id: q.question_id } } })),
    onSuccess: onFlagged,
  });
  // Flagging voids the question in every sitting and can't be undone, so it asks first.
  const [confirming, setConfirming] = useState(false);
  const options = q.review ?? [];
  const voided = q.voided || flag.isSuccess;
  return (
    <div className="review-item">
      <p className="crumb">
        {q.section} › {q.subtopic}
      </p>
      <RichText text={cleanStem(q.stem, q.kind)} className="stem" />
      {q.code ? (
        <pre className="code">
          <code data-lang={q.code_lang}>{q.code}</code>
        </pre>
      ) : null}
      {voided ? null : <p className={q.correct ? "verdict right" : "verdict wrong"}>{verdict(options, q.kind)}</p>}
      <AnsweredOptions options={options} kind={q.kind} />
      {q.dispute ? (
        <p className="note">
          Claude thinks this key may be wrong: <InlineText text={q.dispute} />
        </p>
      ) : null}
      {voided ? (
        <p className="small muted">
          Voided. It no longer counts in any sitting of this paper, and any mistake it recorded was undone.
        </p>
      ) : confirming ? (
        <div className="confirm" role="alertdialog" aria-label="Flag as wrong">
          <p>
            Flag as wrong? It stops counting in every sitting of this paper, its look-alikes are removed, and any mistake it
            recorded is undone.
          </p>
          <div className="actions">
            <button className="primary" disabled={flag.isPending} onClick={() => flag.mutate()}>
              Flag as wrong
            </button>
            <button className="secondary" onClick={() => setConfirming(false)}>
              Cancel
            </button>
          </div>
        </div>
      ) : (
        <button className="link quiet" onClick={() => setConfirming(true)}>
          Flag as wrong
        </button>
      )}
      {flag.error ? <p className="error">{message(flag.error)}</p> : null}
    </div>
  );
}

function Strip({ qs, onFlagged }: { qs: Q[]; onFlagged: () => void }) {
  const [open, setOpen] = useState<number | null>(qs.find((q) => !q.correct && !q.voided)?.position ?? null);
  const q = qs.find((x) => x.position === open);
  return (
    <section className="review">
      <h3>Every question</h3>
      <div className="strip" role="tablist" aria-label="Questions in this paper">
        {qs.map((x) => {
          const state = x.voided ? "voided" : x.correct ? "right" : "wrong";
          return (
            <button
              key={x.position}
              role="tab"
              aria-selected={x.position === open}
              className={`strip-cell ${state}${x.position === open ? " open" : ""}`}
              onClick={() => setOpen(x.position === open ? null : x.position)}
              title={`Question ${x.position}: ${state}`}
            >
              {state === "voided" ? "Voided" : state === "right" ? "✓" : "✗"} {x.position}
            </button>
          );
        })}
      </div>
      {q ? (
        <OpenQuestion key={q.position} q={q} onFlagged={onFlagged} />
      ) : (
        <p className="small muted">Pick a question to see it again with the key and every explanation.</p>
      )}
    </section>
  );
}

/** The results of a submitted sitting. */
export function SittingResults({ sitting }: { sitting: S["SittingView"] }) {
  const qc = useQueryClient();
  const r = sitting.results;
  const drill = useMutation({
    mutationFn: async () => unwrap(await api.POST("/api/sittings/{id}/drill", { params: { path: { id: sitting.id } } })),
    onSuccess: (s) => go(`#/quiz/${s.quiz_id}`),
  });
  const qs = sitting.questions ?? [];
  const voided = r ? voidedText(r.voided) : "";
  return (
    <main className="page narrow">
      <article className="card">
        <h1>{sitting.exam}</h1>
        {r ? (
          <>
            <p>{scoreLine(sitting.paper, r.right, r.counted, r.used_seconds, sitting.resit)}</p>
            <p className="muted small">
              {guideLine(r.pass_mark, r.pass_scale)}
              {voided ? ` · ${voided}` : ""}
            </p>
            {sitting.timed_out ? <p className="note">Time ran out, so the paper was submitted for you.</p> : null}
            <ul className="section-scores">
              {(r.sections ?? []).map((s) => (
                <li key={s.name}>{sectionScore(s.name, s.right, s.counted)}</li>
              ))}
            </ul>
            <Debrief sitting={sitting} debrief={r.debrief} />
            {r.drill_left > 0 ? (
              <div className="actions">
                <button className="primary" disabled={drill.isPending} onClick={() => drill.mutate()}>
                  {drillLabel(r.drill_left)}
                </button>
              </div>
            ) : null}
            {drill.error ? <p className="error">{message(drill.error)}</p> : null}
          </>
        ) : null}
        {qs.length > 0 ? (
          <Strip qs={qs} onFlagged={() => void qc.invalidateQueries({ queryKey: ["sitting", sitting.id] })} />
        ) : null}
        <p>
          <a href={`#/exam/${sitting.exam_id}`}>Back to the exam</a>
        </p>
      </article>
    </main>
  );
}
