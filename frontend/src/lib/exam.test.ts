import { describe, expect, it } from "vitest";
import {
  clock,
  drillLabel,
  guideLine,
  msLeft,
  pendingDebrief,
  reviewCounts,
  rubricLine,
  rubricNote,
  rubricSource,
  scoreLine,
  sectionScore,
  sitConfirm,
  timeUp,
  usedText,
  voidedText,
} from "./exam";

describe("clock", () => {
  it("shows h:mm:ss and never goes negative", () => {
    expect(clock(6_432_000)).toBe("1:47:12");
    expect(clock(249_000)).toBe("0:04:09");
    expect(clock(-5000)).toBe("0:00:00");
  });
});

describe("msLeft", () => {
  it("uses the server's clock, not the browser's", () => {
    const serverNow = "2026-11-22T10:00:30Z";
    const deadline = "2026-11-22T10:10:30Z";
    const fetchedAt = 1_000_000; // browser clock, unrelated to the server's
    expect(msLeft(deadline, serverNow, fetchedAt, fetchedAt)).toBe(600_000);
    expect(msLeft(deadline, serverNow, fetchedAt, fetchedAt + 60_000)).toBe(540_000);
  });
  it("never goes below zero", () => {
    expect(msLeft("2026-11-22T10:00:00Z", "2026-11-22T10:00:30Z", 0, 5000)).toBe(0);
  });
});

describe("timeUp", () => {
  it("is true once no time is left", () => {
    expect(timeUp(0)).toBe(true);
    expect(timeUp(-1000)).toBe(true);
  });
  it("is false while time is left, or with no clock to go by", () => {
    expect(timeUp(1)).toBe(false);
    expect(timeUp(600_000)).toBe(false);
    expect(timeUp(Number.NaN)).toBe(false);
  });
});

describe("usedText", () => {
  it("shows h:mm", () => {
    expect(usedText(7080)).toBe("1:58");
    expect(usedText(300)).toBe("0:05");
  });
});

describe("scoreLine", () => {
  it("states paper, score, percent and time used", () => {
    expect(scoreLine(2, 49, 65, 7080, false)).toBe("Paper 2 · 49 / 65 (75%) · 1:58 used");
    expect(scoreLine(2, 49, 65, 7080, true)).toBe("Paper 2 · 49 / 65 (75%) · 1:58 used · resit");
  });
  it("copes with nothing counted", () => {
    expect(scoreLine(1, 0, 0, 0, false)).toBe("Paper 1 · 0 / 0 (0%) · 0:00 used");
  });
});

describe("rubricLine", () => {
  it("states the time limit, the length and the multiple-response questions", () => {
    expect(rubricLine(130, 65, 13)).toBe("130 minutes · 65 questions (13 multiple response)");
  });
  it("leaves the multiple-response count out when there are none", () => {
    expect(rubricLine(90, 50, 0)).toBe("90 minutes · 50 questions");
  });
});

describe("rubricNote", () => {
  it("says the rubric can still change before Paper 1 is written", () => {
    expect(rubricNote(false, false)).toBe("You can still change this rubric in the chat until Paper 1 is written.");
  });
  it("says nothing while Paper 1 is being written, or once a paper exists", () => {
    expect(rubricNote(false, true)).toBe("");
    expect(rubricNote(true, false)).toBe("");
    expect(rubricNote(true, true)).toBe("");
  });
});

describe("sitConfirm", () => {
  it("warns that the clock starts at once and doesn't stop", () => {
    expect(sitConfirm(2, 130, false)).toBe("Start paper 2? The 130-minute clock starts now and doesn't stop.");
  });
  it("names a resit", () => {
    expect(sitConfirm(2, 130, true)).toBe("Start a resit of paper 2? The 130-minute clock starts now and doesn't stop.");
  });
});

describe("guideLine", () => {
  it("explains scaled and plain pass marks", () => {
    expect(guideLine(720, 1000)).toBe("pass mark 720 scaled (≈72% raw)");
    expect(guideLine(70, 100)).toBe("pass mark 70%");
  });
});

describe("reviewCounts", () => {
  const q = (chosen: number[], marked = false) => ({ chosen, marked });
  it("lists unanswered and marked, dropping zeros", () => {
    const qs = [...Array(4).fill(q([])), ...Array(7).fill(q([1], true)), q([1])];
    expect(reviewCounts(qs)).toBe("4 unanswered · 7 marked");
    expect(reviewCounts([q([]), q([1])])).toBe("1 unanswered");
    expect(reviewCounts([q([1], true)])).toBe("1 marked");
    expect(reviewCounts([q([1])])).toBe("All answered");
  });
});

describe("pendingDebrief", () => {
  const view = (status: string, job_id: number | null) => ({ results: { debrief: { status, job_id } } });
  it("is the debrief job a submit queued, still to run or running", () => {
    expect(pendingDebrief(view("queued", 7))).toBe(7);
    expect(pendingDebrief(view("running", 7))).toBe(7);
  });
  it("is null with no debrief pending", () => {
    expect(pendingDebrief(view("none", null))).toBeNull();
    expect(pendingDebrief(view("done", 7))).toBeNull();
    expect(pendingDebrief(view("failed", 7))).toBeNull();
    expect(pendingDebrief(view("queued", null))).toBeNull();
    expect(pendingDebrief({ results: null })).toBeNull();
  });
});

describe("small lines", () => {
  it("words section scores, voided questions and the drill", () => {
    expect(sectionScore("Section A", 15, 19)).toBe("Section A · 15 / 19");
    expect(voidedText(1)).toBe("1 voided");
    expect(voidedText(0)).toBe("");
    expect(drillLabel(16)).toBe("Drill my misses · 16");
  });
});

describe("rubricSource", () => {
  const g = {
    title: "Example Associate (EX-100)",
    url: "https://docs.aws.amazon.com/ex/ex-100.html",
    version: "1.1",
    date: "29 October 2026",
    read_at: "2026-11-25T12:00:00Z",
    changed: false,
  };
  it("names the guide, its site, version, date and when it was read", () => {
    expect(rubricSource(g)).toEqual({
      title: "Example Associate (EX-100)",
      href: "https://docs.aws.amazon.com/ex/ex-100.html",
      rest: " on docs.aws.amazon.com, version 1.1, 29 October 2026. Read 25 November 2026.",
    });
  });
  it("says when the rubric was changed in the chat since", () => {
    expect(rubricSource({ ...g, changed: true }).rest).toBe(
      " on docs.aws.amazon.com, version 1.1, 29 October 2026. Read 25 November 2026, then changed in the chat.",
    );
  });
  it("leaves out a version and date the guide doesn't give", () => {
    expect(rubricSource({ ...g, version: "", date: "" }).rest).toBe(" on docs.aws.amazon.com. Read 25 November 2026.");
  });
  it("links only an https address", () => {
    expect(rubricSource({ ...g, url: "http://docs.aws.amazon.com/x" })).toMatchObject({
      href: null,
      rest: ", version 1.1, 29 October 2026. Read 25 November 2026.",
    });
    expect(rubricSource({ ...g, url: "javascript:alert(1)" }).href).toBeNull();
  });
});
