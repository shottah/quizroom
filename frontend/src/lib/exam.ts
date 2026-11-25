const pad = (n: number) => String(n).padStart(2, "0");

/** A countdown as h:mm:ss, never negative. */
export function clock(ms: number): string {
  const total = Math.floor(Math.max(0, ms) / 1000);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  return `${h}:${pad(m)}:${pad(total % 60)}`;
}

/** Milliseconds left, measured on the server's clock: the deadline minus the
 * server's time when fetched, minus the time since (by the browser's own
 * elapsed clock, so a browser clock that disagrees with the server is harmless). */
export function msLeft(deadline: string, serverNow: string, fetchedAt: number, now: number): number {
  const atFetch = Date.parse(deadline) - Date.parse(serverNow);
  return Math.max(0, atFetch - (now - fetchedAt));
}

/** No time is left: the clock shows 0:00:00. Without a clock to go by (an
 * unreadable deadline) it never is. */
export function timeUp(ms: number): boolean {
  return Number.isFinite(ms) && ms <= 0;
}

/** Time used as h:mm. */
export function usedText(seconds: number): string {
  const total = Math.floor(Math.max(0, seconds) / 60);
  return `${Math.floor(total / 60)}:${pad(total % 60)}`;
}

export function scoreLine(paper: number, right: number, counted: number, usedSeconds: number, resit: boolean): string {
  const pct = counted > 0 ? Math.round((right / counted) * 100) : 0;
  const line = `Paper ${paper} · ${right} / ${counted} (${pct}%) · ${usedText(usedSeconds)} used`;
  return resit ? `${line} · resit` : line;
}

/** The rubric's time limit and length, with the multiple-response questions when there are any. */
export function rubricLine(minutes: number, length: number, choose: number): string {
  const line = `${minutes} minutes · ${length} questions`;
  return choose > 0 ? `${line} (${choose} multiple response)` : line;
}

/** The note under an exam's rubric, or "" for none: none once a paper
 * exists, nor while Paper 1 is being written. */
export function rubricNote(locked: boolean, writing: boolean): string {
  return locked || writing ? "" : "You can still change this rubric in the chat until Paper 1 is written.";
}

/** The question "Sit paper N" or "Resit paper N" asks before the clock starts. */
export function sitConfirm(paper: number, minutes: number, resit: boolean): string {
  const start = resit ? `Start a resit of paper ${paper}?` : `Start paper ${paper}?`;
  return `${start} The ${minutes}-minute clock starts now and doesn't stop.`;
}

export function guideLine(passMark: number, passScale: number): string {
  if (passScale === 100) return `pass mark ${passMark}%`;
  return `pass mark ${passMark} scaled (≈${Math.round((passMark / passScale) * 100)}% raw)`;
}

export type GuideSource = { title: string; url: string; version: string; date: string; read_at: string; changed: boolean };

/** The line under a looked-up rubric, in parts: "From " + title (a link when href isn't null) + rest. */
export function rubricSource(g: GuideSource): { title: string; href: string | null; rest: string } {
  let url: URL | null = null;
  try {
    url = new URL(g.url);
  } catch {
    // not an address: no link and no site
  }
  const https = url !== null && url.protocol === "https:";
  const read = new Date(g.read_at).toLocaleDateString("en-GB", { day: "numeric", month: "long", year: "numeric" });
  const when = `Read ${read}${g.changed ? ", then changed in the chat" : ""}.`;
  const site = https && url ? ` on ${url.hostname}` : "";
  const given = [g.version && `version ${g.version}`, g.date].filter(Boolean);
  return { title: g.title, href: https ? g.url : null, rest: `${site}${given.map((p) => `, ${p}`).join("")}. ${when}` };
}

export function reviewCounts(qs: { chosen: number[]; marked: boolean }[]): string {
  const unanswered = qs.filter((q) => q.chosen.length === 0).length;
  const marked = qs.filter((q) => q.marked).length;
  const parts = [unanswered > 0 && `${unanswered} unanswered`, marked > 0 && `${marked} marked`].filter(Boolean);
  return parts.length ? parts.join(" · ") : "All answered";
}

export function sectionScore(name: string, right: number, counted: number): string {
  return `${name} · ${right} / ${counted}`;
}

/** The debrief job a submitted sitting's results show still to run or
 * running, for the chat to follow; null when there's none. */
export function pendingDebrief(view: { results: { debrief: { status: string; job_id: number | null } } | null }): number | null {
  const d = view.results?.debrief;
  if (!d || d.job_id === null || (d.status !== "queued" && d.status !== "running")) return null;
  return d.job_id;
}

export function voidedText(n: number): string {
  return n > 0 ? `${n} voided` : "";
}

export function drillLabel(n: number): string {
  return `Drill my misses · ${n}`;
}
