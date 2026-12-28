// @vitest-environment node
import { describe, expect, it } from "vitest";
import { isAbsoluteRemotePath, joinRemotePath } from "./fileTransfer";

describe("isAbsoluteRemotePath", () => {
  it("accepts Windows drive, UNC, and POSIX absolute paths", () => {
    expect(isAbsoluteRemotePath("C:\\Temp\\a.txt")).toBe(true);
    expect(isAbsoluteRemotePath("d:\\a")).toBe(true);
    expect(isAbsoluteRemotePath("\\\\srv\\share\\f.bin")).toBe(true);
    expect(isAbsoluteRemotePath("/tmp/example.txt")).toBe(true);
    expect(isAbsoluteRemotePath("/a")).toBe(true);
  });

  it("rejects relative, bare drive, and empty paths", () => {
    expect(isAbsoluteRemotePath("")).toBe(false);
    expect(isAbsoluteRemotePath("   ")).toBe(false);
    expect(isAbsoluteRemotePath("foo\\bar.txt")).toBe(false);
    expect(isAbsoluteRemotePath("C:\\")).toBe(false);
    expect(isAbsoluteRemotePath("relative/path")).toBe(false);
  });
});

describe("joinRemotePath", () => {
  it("joins Windows paths without duplicate separators", () => {
    expect(joinRemotePath("C:\\Users\\Public\\Desktop", "a.txt")).toBe(
      "C:\\Users\\Public\\Desktop\\a.txt",
    );
    expect(joinRemotePath("C:\\Temp\\", "a.txt")).toBe("C:\\Temp\\a.txt");
    expect(joinRemotePath("C:\\", "a.txt")).toBe("C:\\a.txt");
    expect(joinRemotePath("\\\\srv\\share", "dir\\f.bin")).toBe("\\\\srv\\share\\dir\\f.bin");
  });

  it("joins POSIX paths cleanly", () => {
    expect(joinRemotePath("/tmp", "a.txt", "linux")).toBe("/tmp/a.txt");
    expect(joinRemotePath("/tmp/", "a.txt", "linux")).toBe("/tmp/a.txt");
    expect(joinRemotePath("/", "a.txt", "linux")).toBe("/a.txt");
    expect(joinRemotePath("/tmp", "/a.txt", "linux")).toBe("/tmp/a.txt");
  });
});
