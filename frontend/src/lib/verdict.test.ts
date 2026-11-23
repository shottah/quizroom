import { describe, expect, it } from "vitest";
import { askWhy, chooseLabel, cleanStem, optionTag, verdict } from "./verdict";

const o = (correct: boolean, chosen: boolean) => ({ correct, chosen });

describe("verdict", () => {
  it("single, right", () => {
    expect(verdict([o(false, false), o(true, true), o(false, false), o(false, false)], "single")).toBe("Right.");
  });

  it("single, wrong: names the right letter as shown", () => {
    expect(verdict([o(false, true), o(false, false), o(true, false), o(false, false)], "single")).toBe(
      "Not quite. The answer is C.",
    );
  });

  it("pick-all, every correct option and nothing else", () => {
    expect(verdict([o(true, true), o(false, false), o(true, true), o(true, true), o(false, false)], "multi")).toBe(
      "Right: you found all 3 correct options.",
    );
  });

  it("pick-all, some missed", () => {
    expect(verdict([o(true, true), o(false, false), o(true, true), o(true, false), o(false, false)], "multi")).toBe(
      "Not quite. You found 2 of 3 correct options.",
    );
  });

  it("pick-all, all found plus a wrong pick", () => {
    expect(verdict([o(true, true), o(false, true), o(true, true), o(true, true), o(false, false)], "multi")).toBe(
      "Not quite. You picked 1 wrong option.",
    );
  });

  it("pick-all, some missed and wrong picks", () => {
    expect(verdict([o(true, true), o(false, true), o(true, true), o(true, false), o(false, false)], "multi")).toBe(
      "Not quite. You found 2 of 3 correct options and picked 1 wrong.",
    );
  });

  it("pick-all, nothing correct", () => {
    expect(verdict([o(true, false), o(false, true), o(true, false), o(false, true)], "multi")).toBe(
      "Not quite. You found 0 of 2 correct options and picked 2 wrong.",
    );
  });
});

describe("verdict · nothing picked (a blank answer in a sitting)", () => {
  it("single: says it wasn't answered and names the answer", () => {
    expect(verdict([o(false, false), o(false, false), o(true, false), o(false, false)], "single")).toBe(
      "Not answered. The answer is C.",
    );
  });

  it("choose: names the answers", () => {
    expect(verdict([o(false, false), o(false, false), o(false, false), o(true, false), o(true, false)], "choose")).toBe(
      "Not answered. The answers are D and E.",
    );
  });

  it("pick-all: names the answers, or the one answer", () => {
    expect(verdict([o(true, false), o(false, false), o(true, false), o(true, false)], "multi")).toBe(
      "Not answered. The answers are A, C and D.",
    );
    expect(verdict([o(false, false), o(true, false), o(false, false)], "multi")).toBe("Not answered. The answer is B.");
  });
});

describe("optionTag", () => {
  it("single: only the chosen option is tagged", () => {
    expect(optionTag(o(false, true), "single")).toBe("your answer");
    expect(optionTag(o(true, true), "single")).toBe("your answer");
    expect(optionTag(o(true, false), "single")).toBe("");
  });

  it("pick-all: picks and missed correct options", () => {
    expect(optionTag(o(true, true), "multi")).toBe("you picked");
    expect(optionTag(o(false, true), "multi")).toBe("you picked");
    expect(optionTag(o(true, false), "multi")).toBe("you missed this");
    expect(optionTag(o(false, false), "multi")).toBe("");
  });
});

describe("askWhy", () => {
  it("single: asks about the pick and the answer", () => {
    expect(askWhy([o(false, true), o(false, false), o(true, false), o(false, false)], "single")).toBe(
      "Why is A wrong, and why is C right?",
    );
    expect(askWhy([o(false, false), o(true, true), o(false, false), o(false, false)], "single")).toBe("Why is B right?");
  });

  it("pick-all: lists the letters", () => {
    expect(askWhy([o(true, true), o(false, true), o(true, false), o(true, false), o(false, false)], "multi")).toBe(
      "Why is my answer (A and B) wrong, and why are A, C and D right?",
    );
    expect(askWhy([o(true, true), o(false, false), o(true, true), o(false, false)], "multi")).toBe("Why are A and C right?");
  });
});

describe("cleanStem", () => {
  it("drops a trailing pick-all instruction from pick-all stems", () => {
    expect(cleanStem("Which are true? (Pick all that apply.)", "multi")).toBe("Which are true?");
    expect(cleanStem("Which are true? (select all that apply)", "multi")).toBe("Which are true?");
  });

  it("leaves everything else alone", () => {
    expect(cleanStem("Which is true? (Pick all that apply.)", "single")).toBe("Which is true? (Pick all that apply.)");
    expect(cleanStem("Which are true?", "multi")).toBe("Which are true?");
    expect(cleanStem("Does (pick all that apply) mean anything here?", "multi")).toBe("Does (pick all that apply) mean anything here?");
  });
});

describe("verdict · choose", () => {
  const opt = (correct: boolean, chosen: boolean) => ({ correct, chosen });
  it("says Right. when both answers are picked", () => {
    expect(verdict([opt(false, false), opt(true, true), opt(false, false), opt(true, true), opt(false, false)], "choose")).toBe("Right.");
  });
  it("names the correct letters when wrong", () => {
    const o = [opt(false, false), opt(true, true), opt(false, false), opt(true, false), opt(false, true)];
    expect(verdict(o, "choose")).toBe("Not quite. The answers are B and D.");
  });
  it("tags options like multi", () => {
    for (const o of [opt(true, true), opt(true, false), opt(false, true), opt(false, false)]) {
      expect(optionTag(o, "choose")).toBe(optionTag(o, "multi"));
    }
  });
  it("strips the Choose instruction from the stem", () => {
    expect(cleanStem("Which two? (Choose two.)", "choose")).toBe("Which two?");
  });
  it("labels the pill", () => {
    expect(chooseLabel(2)).toBe("Choose TWO");
    expect(chooseLabel(3)).toBe("Choose THREE");
  });
});
