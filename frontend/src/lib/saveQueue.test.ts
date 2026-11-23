import { describe, expect, it } from "vitest";
import { saveQueue } from "./saveQueue";

function recorder(fail: (position: number) => boolean = () => false) {
  const sent: [number, string][] = [];
  const gates: (() => void)[] = [];
  const send = (position: number, v: string) =>
    new Promise<void>((resolve, reject) => {
      gates.push(() => {
        sent.push([position, v]);
        if (fail(position)) reject(new Error("no"));
        else resolve();
      });
    });
  const release = async () => {
    while (gates.length) {
      gates.shift()!();
      await Promise.resolve();
      await Promise.resolve();
    }
  };
  return { sent, send, release };
}

describe("saveQueue", () => {
  it("still sends after an empty drain", async () => {
    const r = recorder();
    const q = saveQueue(r.send);
    await q.drain();
    const p = q.enqueue(1, "a");
    await new Promise((res) => setTimeout(res, 0));
    await r.release();
    await p;
    expect(r.sent).toEqual([[1, "a"]]);
  });

  it("sends in order and keeps only the latest per position", async () => {
    const r = recorder();
    const q = saveQueue(r.send);
    const p = q.enqueue(1, "a");
    void q.enqueue(2, "b");
    void q.enqueue(2, "c");
    void q.enqueue(3, "d");
    await new Promise((res) => setTimeout(res, 0));
    await r.release();
    await new Promise((res) => setTimeout(res, 0));
    await r.release();
    await new Promise((res) => setTimeout(res, 0));
    await r.release();
    await p;
    expect(r.sent).toEqual([
      [1, "a"],
      [2, "c"],
      [3, "d"],
    ]);
  });

  it("keeps a failed save and sends it again on retry", async () => {
    let bad = true;
    const r = recorder(() => bad);
    const q = saveQueue(r.send);
    const p = q.enqueue(4, "x");
    await new Promise((res) => setTimeout(res, 0));
    await r.release();
    await p;
    expect([...q.failed.keys()]).toEqual([4]);
    bad = false;
    const again = q.retry();
    await new Promise((res) => setTimeout(res, 0));
    await r.release();
    await again;
    expect(q.failed.size).toBe(0);
    expect(r.sent).toEqual([
      [4, "x"],
      [4, "x"],
    ]);
  });
});
