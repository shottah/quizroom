import { describe, expect, it } from "vitest";
import {
  clock,
  drillLabel,
  guideLine,
  msLeft,
  reviewCounts,
  scoreLine,
  sectionScore,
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

describe("small lines", () => {
  it("words section scores, voided questions and the drill", () => {
    expect(sectionScore("Section A", 15, 19)).toBe("Section A · 15 / 19");
    expect(voidedText(1)).toBe("1 voided");
    expect(voidedText(0)).toBe("");
    expect(drillLabel(16)).toBe("Drill my misses · 16");
  });
});
