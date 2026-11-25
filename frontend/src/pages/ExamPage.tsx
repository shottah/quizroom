import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, isDown, message, unwrap, visibleError, type S } from "../api/client";
import { useChat, useSetChatPage } from "../chatContext";
import { RichText } from "../components/RichText";
import { useStatus } from "../hooks";
import { dateText } from "../lib/due";
import { clock, guideLine, rubricLine, rubricNote, rubricSource, sitConfirm, voidedText } from "../lib/exam";
import { go } from "../router";

function GuideSource({ g }: { g: S["GuideView"] }) {
  const { title, href, rest } = rubricSource(g);
  return (
    <p className="muted">
      From{" "}
      {href ? (
        <a href={href} target="_blank" rel="noopener noreferrer">
          {title} ↗
        </a>
      ) : (
        title
      )}
      {rest}
    </p>
  );
}

function SittingRow({ s, open, now }: { s: S["SittingBrief"]; open: S["OpenSitting"]; now: number }) {
  const isOpen = open !== null && open.id === s.id;
  const parts: string[] = [dateText(s.started_at)];
  if (isOpen) parts.push(`Resume · ${clock(Date.parse(open.deadline) - now)} left`);
  else if (s.submitted) parts.push(`${s.right} / ${s.counted} (${s.percent}%)`);
  else parts.push("Not submitted");
  if (s.resit) parts.push("Resit");
  if (s.timed_out) parts.push("Time ran out");
  return (
    <li>
      <a href={`#/sitting/${s.id}`}>{parts.join(" · ")}</a>
    </li>
  );
}

export function ExamPage({ id }: { id: number }) {
  const qc = useQueryClient();
  const status = useStatus();
  const { setOpen, trackJob, pendingJob } = useChat();
  const exam = useQuery({
    queryKey: ["exam", id],
    queryFn: async () => unwrap(await api.GET("/api/exams/{id}", { params: { path: { id } } })),
    refetchInterval: (q) => (q.state.data?.writing ? 3000 : false),
  });
  useSetChatPage({ page: "exam", topic: exam.data?.topic ?? "", question_id: 0, chosen: [] });

  const write = useMutation({
    mutationFn: async () => unwrap(await api.POST("/api/exams/{id}/papers", { params: { path: { id } } })),
    onSuccess: (a) => {
      trackJob(a.job_id);
      setOpen(true);
      void qc.invalidateQueries({ queryKey: ["chat"] });
      void qc.invalidateQueries({ queryKey: ["exam", id] });
    },
  });
  const sit = useMutation({
    mutationFn: async (paper: number) => unwrap(await api.POST("/api/papers/{id}/sittings", { params: { path: { id: paper } } })),
    onSuccess: (a) => {
      void qc.invalidateQueries({ queryKey: ["exam"] });
      go(`#/sitting/${a.sitting_id}`);
    },
  });

  // The paper whose "Sit paper N" was pressed: its clock starts only on Start.
  const [confirming, setConfirming] = useState<number | null>(null);
  const hasOpen = exam.data?.open != null;
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!hasOpen) return;
    setNow(Date.now());
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [hasOpen]);

  if (exam.isPending)
    return (
      <main className="page">
        <p className="muted">Loading…</p>
      </main>
    );
  if (exam.error)
    return (
      <main className="page">
        {visibleError(exam.error, isDown(status.error)) ? <p className="error">{visibleError(exam.error, isDown(status.error))}</p> : null}
      </main>
    );

  const e = exam.data;
  const papers = e.papers ?? [];
  const sections = e.sections ?? [];
  const open = e.open;
  const writing = e.writing || write.isPending || pendingJob !== null;
  const note = rubricNote(e.locked, writing);

  return (
    <main className="page">
      <header className="page-head">
        <h1>
          <a href={`#/topic/${encodeURIComponent(e.topic)}`}>
            {e.code} · {e.name}
          </a>
        </h1>
      </header>

      <section className="card">
        <h2>Rubric</h2>
        <p>{rubricLine(e.minutes, e.length, e.choose)}</p>
        <p className="muted">{guideLine(e.pass_mark, e.pass_scale)}</p>
        {e.guide && <GuideSource g={e.guide} />}
        <table className="table">
          <thead>
            <tr>
              <th>Section</th>
              <th>Questions</th>
              <th>Covers</th>
            </tr>
          </thead>
          <tbody>
            {sections.map((s) => (
              <tr key={s.name}>
                <td>{s.name}</td>
                <td>{s.questions}</td>
                <td>
                  <RichText text={s.covers} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {e.notes ? <RichText text={e.notes} /> : null}
        {note ? <p className="note">{note}</p> : null}
      </section>

      <section className="card">
        <h2>Papers</h2>
        {papers.length === 0 ? <p className="muted">No papers yet.</p> : null}
        {papers.map((p) => {
          const sittings = p.sittings ?? [];
          const taken = sittings.some((s) => s.submitted);
          const v = voidedText(p.voided);
          return (
            <div key={p.id} className="paper-row">
              <div className="action-row">
                <strong>
                  Paper {p.number} · {p.questions} questions
                </strong>
                {v ? <span className="muted small">{v}</span> : null}
                {confirming === p.id ? null : (
                  <button className="secondary" disabled={open !== null || sit.isPending} onClick={() => setConfirming(p.id)}>
                    {taken ? "Resit" : "Sit"} paper {p.number}
                  </button>
                )}
              </div>
              {confirming === p.id ? (
                <div className="confirm" role="alertdialog" aria-label={`${taken ? "Resit" : "Sit"} paper ${p.number}`}>
                  <p>{sitConfirm(p.number, e.minutes, taken)}</p>
                  <div className="actions">
                    <button className="primary" disabled={open !== null || sit.isPending} onClick={() => sit.mutate(p.id)}>
                      Start
                    </button>
                    <button className="secondary" onClick={() => setConfirming(null)}>
                      Not yet
                    </button>
                  </div>
                </div>
              ) : null}
              {sittings.length > 0 ? (
                <ul className="sitting-list">
                  {sittings.map((s) => (
                    <SittingRow key={s.id} s={s} open={open} now={now} />
                  ))}
                </ul>
              ) : null}
            </div>
          );
        })}
        {open ? (
          <p className="note">
            <a href={`#/sitting/${open.id}`}>
              Finish your open sitting ({open.exam} paper {open.paper}) first.
            </a>
          </p>
        ) : null}
        {sit.error ? <p className="error">{message(sit.error)}</p> : null}
      </section>

      <section className="card">
        <h2>Writing</h2>
        <div className="action-row">
          <button className="primary" disabled={writing} onClick={() => write.mutate()}>
            {e.writing ? `Claude is writing paper ${e.next_paper}…` : `Write paper ${e.next_paper}`}
          </button>
        </div>
        {write.error ? <p className="error">{message(write.error)}</p> : null}
      </section>
    </main>
  );
}
