import { describe, expect, it } from "vitest";
import { parseRoute } from "./router";

describe("parseRoute", () => {
  it("parses exam and sitting routes", () => {
    expect(parseRoute("#/exam/7")).toEqual({ name: "exam", id: 7 });
    expect(parseRoute("#/sitting/12")).toEqual({ name: "sitting", id: 12 });
  });
  it("sends a bad id home", () => {
    expect(parseRoute("#/exam/x")).toEqual({ name: "home" });
    expect(parseRoute("#/sitting/")).toEqual({ name: "home" });
  });
  it("keeps the existing routes", () => {
    expect(parseRoute("#/quiz/3")).toEqual({ name: "quiz", id: 3 });
    expect(parseRoute("#/settings")).toEqual({ name: "settings" });
    expect(parseRoute("")).toEqual({ name: "home" });
  });
});
