import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { expectDataFlags, FLAG_EOF, FLAG_PIC, FLAG_SOF, HDR_LEN, parseHdr } from "./proto.js";

const mvp1Fixture = JSON.parse(
  readFileSync(new URL("../../../../proto-fixtures/fixture-mvp1.json", import.meta.url), "utf8"),
);

describe("rtv proto", () => {
  it("rejects short buffers and bad magic", () => {
    expect(parseHdr(new Uint8Array(HDR_LEN - 1))).toBeNull();
    const bad = new Uint8Array(HDR_LEN);
    expect(parseHdr(bad)).toBeNull();
  });

  it("parses valid header bytes and computes expected data flags", () => {
    const buf = new Uint8Array(HDR_LEN);
    buf.set([0x4d, 0x56, 0x50, 0x31]); // MVP1
    const dv = new DataView(buf.buffer);
    buf[4] = FLAG_SOF | FLAG_EOF;
    buf[5] = 0; // blockIdx
    dv.setUint16(6, 0, true); // shardIndex
    dv.setUint16(8, 2, true); // dataShards
    dv.setUint16(10, 1, true); // parityShards
    dv.setUint32(12, 1, true); // blockTotal
    dv.setUint32(16, 42, true); // frameIndex
    buf[20] = 1; // codecId
    buf[21] = 1; // keyframe
    dv.setBigUint64(24, 123456n, true);
    dv.setUint16(32, 1000, true);

    const h = parseHdr(buf);
    expect(h).toEqual({
      flags: FLAG_SOF | FLAG_EOF,
      blockIdx: 0,
      shardIndex: 0,
      dataShards: 2,
      parityShards: 1,
      blockTotal: 1,
      frameIndex: 42,
      codecId: 1,
      keyframe: true,
      captureUnixUs: 123456,
      payloadLen: 1000,
    });
    expect(expectDataFlags(0, 0, 1, true)).toBe(FLAG_SOF | FLAG_EOF);
    expect(expectDataFlags(0, 0, 3, false)).toBe(FLAG_SOF);
    expect(expectDataFlags(0, 1, 3, false)).toBe(FLAG_PIC);
    expect(expectDataFlags(1, 2, 3, true)).toBe(FLAG_EOF);
  });

  it("matches cross-language MVP1 golden fixture", () => {
    expect(mvp1Fixture.cases.length).toBeGreaterThan(0);
    for (const c of mvp1Fixture.cases) {
      const buf = new Uint8Array(Buffer.from(c.headerHex, "hex"));
      expect(parseHdr(buf), c.name).toEqual({
        flags: c.flags,
        blockIdx: c.blockIdx,
        shardIndex: c.shardIndex,
        dataShards: c.dataShards,
        parityShards: c.parityShards,
        blockTotal: c.blockTotal,
        frameIndex: c.frameIndex,
        codecId: c.codecId,
        keyframe: c.keyframe,
        captureUnixUs: c.captureUnixUs,
        payloadLen: c.payloadLen,
      });
    }
  });
});
