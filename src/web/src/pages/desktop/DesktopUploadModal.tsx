import { useEffect, useMemo, useState, type FormEvent } from "react";
import { FILE_MAX_BYTES, isAbsoluteRemotePath, joinRemotePath } from "../../lib/fileTransfer";
import { formatBytes } from "../../lib/sessionUtils";

export const DEFAULT_UPLOAD_DIR = "C:\\Users\\Public\\Desktop";

const UPLOAD_DIR_PRESETS = [
  "C:\\Users\\Public\\Desktop",
  "C:\\Users\\Public\\Downloads",
  "C:\\Temp",
] as const;

interface DesktopUploadModalProps {
  files: File[];
  defaultDir: string;
  onConfirm: (dir: string, targets: { file: File; remotePath: string }[]) => void;
  onCancel: () => void;
}

export function DesktopUploadModal({
  files,
  defaultDir,
  onConfirm,
  onCancel,
}: DesktopUploadModalProps) {
  const [dir, setDir] = useState(defaultDir || DEFAULT_UPLOAD_DIR);
  const validFiles = useMemo(
    () => files.filter((f) => f.size > 0 && f.size <= FILE_MAX_BYTES),
    [files],
  );
  const singleFile = validFiles.length === 1 ? validFiles[0] : null;
  const [singleName, setSingleName] = useState(singleFile?.name ?? "");

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onCancel();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onCancel]);

  const totalBytes = useMemo(() => validFiles.reduce((s, f) => s + f.size, 0), [validFiles]);

  const previewTargets = useMemo(() => {
    if (validFiles.length === 1) {
      const name = singleName.trim() || validFiles[0].name;
      return [{ file: validFiles[0], remotePath: joinRemotePath(dir, name) }];
    }
    return validFiles.map((file) => ({
      file,
      remotePath: joinRemotePath(dir, file.name),
    }));
  }, [dir, singleName, validFiles]);

  const allPathsValid =
    previewTargets.length > 0 && previewTargets.every((t) => isAbsoluteRemotePath(t.remotePath));

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!allPathsValid) return;
    onConfirm(dir.trim(), previewTargets);
  };

  return (
    <div className="dt-overlay" onMouseDown={(e) => e.target === e.currentTarget && onCancel()}>
      <form className="dt-upload-modal" onSubmit={onSubmit}>
        <div className="dt-upload-head">
          <div className="dt-upload-title">Upload to remote desktop</div>
          <span className="mono muted">
            {validFiles.length}/{files.length} valid · {formatBytes(totalBytes)}
          </span>
        </div>

        <div className="dt-file-list">
          {files.map((f, idx) => {
            const tooBig = f.size > FILE_MAX_BYTES;
            const empty = f.size <= 0;
            const bad = tooBig || empty;
            return (
              <div className={`dt-file-item${bad ? " invalid" : ""}`} key={`${f.name}-${idx}`}>
                <span className="dt-file-name mono" title={f.name}>
                  {f.name}
                </span>
                <span className="mono dt-file-size">
                  {empty ? "empty (skipped)" : tooBig ? `${formatBytes(f.size)} (>256 MB)` : formatBytes(f.size)}
                </span>
              </div>
            );
          })}
        </div>

        <label className="dt-upload-field">
          <span>Target remote directory</span>
          <input
            type="text"
            className="mono"
            value={dir}
            onChange={(e) => setDir(e.target.value)}
            placeholder={DEFAULT_UPLOAD_DIR}
            autoFocus
            autoComplete="off"
          />
        </label>

        <div className="dt-preset-row">
          {UPLOAD_DIR_PRESETS.map((preset) => (
            <button
              key={preset}
              type="button"
              className={`dt-preset-chip${dir.trim() === preset ? " active" : ""}`}
              onClick={() => setDir(preset)}
            >
              {preset}
            </button>
          ))}
        </div>

        {singleFile && (
          <label className="dt-upload-field">
            <span>File name</span>
            <input
              type="text"
              className="mono"
              value={singleName}
              onChange={(e) => setSingleName(e.target.value)}
              placeholder={singleFile.name}
              autoComplete="off"
            />
          </label>
        )}

        <div className="dt-upload-preview">
          <span className="muted">Destination:</span>
          {previewTargets.length === 0 ? (
            <span className="dt-err-inline">No valid files (size must be 1 B – 256 MB)</span>
          ) : previewTargets.length === 1 ? (
            <span className="mono dt-preview-path" title={previewTargets[0].remotePath}>
              {previewTargets[0].remotePath}
            </span>
          ) : (
            <span className="mono dt-preview-path" title={dir.trim()}>
              {joinRemotePath(dir, `<${previewTargets.length} files>`)}
            </span>
          )}
        </div>

        {!allPathsValid && previewTargets.length > 0 && (
          <div className="dt-err-inline">Enter an absolute remote path (e.g. C:\Temp or \\srv\share).</div>
        )}

        <div className="dt-pastebox-actions">
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
          <button type="submit" className="btn dt-btn-on" disabled={!allPathsValid}>
            Start Upload{previewTargets.length > 1 ? ` (${previewTargets.length})` : ""}
          </button>
        </div>
      </form>
    </div>
  );
}
