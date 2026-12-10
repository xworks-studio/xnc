//go:build linux

// orchestrate_linux_test.go — tar.gz 在线升级编排单测（linux 运行；布局
// 根与 systemctl 动作经包级 var 注入，不触碰真实 /opt/xnc 与 systemd）。
package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"xnc/proto"
)

type wdRegCall struct {
	unit     string
	delaySec int
	script   string
}

// linuxFixt 重定向安装布局到临时目录并记录 systemctl / systemd-run 动作。
type linuxFixt struct {
	root      string
	versions  string
	restarts  int
	wdRegs    []wdRegCall
	wdDeletes []string
	restore   func()
}

func newLinuxFixt(t *testing.T, currentVersion string) *linuxFixt {
	t.Helper()
	root := t.TempDir()
	f := &linuxFixt{root: root, versions: filepath.Join(root, "versions")}
	// 模拟 install.sh 布局：versions/<cur>/bin/xnc-agent + current 链接。
	require.NoError(t, os.MkdirAll(filepath.Join(f.versions, currentVersion, "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.versions, currentVersion, "bin", "xnc-agent"),
		[]byte("#!/bin/sh\necho "+currentVersion+"\n"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(f.versions, currentVersion), filepath.Join(root, "current")))

	oldRoot, oldVersions, oldCurrent := xncInstallRoot, xncVersionsDir, xncCurrentLink
	oldRestart := systemctlRestart
	oldWdRun, oldWdDel := systemdRunWatchdog, systemdDeleteWatchdog
	xncInstallRoot = root
	xncVersionsDir = f.versions
	xncCurrentLink = filepath.Join(root, "current")
	systemctlRestart = func() error { f.restarts++; return nil }
	systemdRunWatchdog = func(unit string, delaySec int, scriptPath string) error {
		f.wdRegs = append(f.wdRegs, wdRegCall{unit: unit, delaySec: delaySec, script: scriptPath})
		return nil
	}
	systemdDeleteWatchdog = func(unit string) error {
		f.wdDeletes = append(f.wdDeletes, unit)
		return nil
	}
	f.restore = func() {
		xncInstallRoot, xncVersionsDir, xncCurrentLink = oldRoot, oldVersions, oldCurrent
		systemctlRestart = oldRestart
		systemdRunWatchdog, systemdDeleteWatchdog = oldWdRun, oldWdDel
	}
	t.Cleanup(f.restore)
	return f
}

// buildTarball 构造制品：bin/xnc-agent 为 shell 脚本（--version 输出 ver）。
func buildTarball(t *testing.T, ver string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	script := "#!/bin/sh\necho " + ver + "\n"
	hdr := &tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}
	require.NoError(t, tw.WriteHeader(hdr))
	hdr = &tar.Header{Name: "bin/xnc-agent", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(script))}
	require.NoError(t, tw.WriteHeader(hdr))
	_, err := tw.Write([]byte(script))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func newLinuxUpdater(t *testing.T, server, stateDir, version string) *Updater {
	t.Helper()
	u := &Updater{ServerURL: server, StateDir: stateDir, Version: version,
		Log: slog.Default(), now: func() time.Time { return time.Now() }}
	u.platform()
	return u
}

func TestLinuxApplyTarballUpdate(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	payload := buildTarball(t, "0.2.0")
	sum := sha256.Sum256(payload)
	m := &SetupManifest{Version: "0.2.0", URL: "/dl",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(payload))}
	// download 需要真 HTTP 源（applyUpdate 第 1 步）。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl" {
			_, _ = w.Write(payload)
			return
		}
		_ = json.NewEncoder(w).Encode(m)
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	u := newLinuxUpdater(t, srv.URL, stateDir, "0.1.0")
	require.NoError(t, u.applyUpdate(context.Background(), m))

	// 版本目录落位 + current 切换 + 重启一次 + pending 标记。
	target := filepath.Join(f.versions, "0.2.0", "bin", "xnc-agent")
	require.FileExists(t, target)
	link, err := os.Readlink(filepath.Join(f.root, "current"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(f.versions, "0.2.0"), filepath.Clean(link))
	assert.Equal(t, 1, f.restarts)
	_, perr := os.Stat(filepath.Join(stateDir, pendingName))
	assert.NoError(t, perr, "pending marker expected (awaiting self-check)")
	// 外部看门狗已写入 watchdog.sh 并经 systemd-run 注册。
	require.Len(t, f.wdRegs, 1)
	assert.Equal(t, linuxWatchdogUnit, f.wdRegs[0].unit)
	assert.Equal(t, filepath.Join(stateDir, linuxWatchdogFile), f.wdRegs[0].script)
	assert.Greater(t, f.wdRegs[0].delaySec, 0)
	require.FileExists(t, filepath.Join(stateDir, linuxWatchdogFile))
	// 回滚源形态：无缓存 tarball，但版本目录 0.1.0 在（rollbackReady）。
	assert.True(t, u.rollbackReady("0.1.0"))
}

func TestLinuxRollbackViaVersionDir(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	// current 已指向坏版本 0.2.0（无对应目录也行——仅链接名义）。
	require.NoError(t, os.Remove(filepath.Join(f.root, "current")))
	require.NoError(t, os.Symlink(filepath.Join(f.versions, "0.2.0"), filepath.Join(f.root, "current")))

	stateDir := t.TempDir()
	u := newLinuxUpdater(t, "https://xnc.invalid", stateDir, "0.2.0")
	p := &PendingUpdate{From: "0.1.0", To: "0.2.0",
		StartedAt: time.Now().UTC(), Deadline: time.Now().Add(15 * time.Minute).UTC()}
	require.NoError(t, SavePending(stateDir, p))

	require.NoError(t, u.Rollback(p, "self-check: services unhealthy"))
	link, err := os.Readlink(filepath.Join(f.root, "current"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(f.versions, "0.1.0"), filepath.Clean(link))
	assert.Equal(t, 1, f.restarts)
	_, err = os.Stat(filepath.Join(stateDir, pendingName))
	assert.True(t, os.IsNotExist(err), "pending must be cleared after rollback")
	assert.Equal(t, []string{linuxWatchdogUnit}, f.wdDeletes)
}

func TestLinuxPayloadVersionMismatch(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	// 文件名宣称 0.2.0，包内二进制自报 0.3.0 → 拒绝。
	payload := buildTarball(t, "0.3.0")
	staged := filepath.Join(t.TempDir(), "xnc-linux-amd64-0.2.0.tar.gz")
	require.NoError(t, os.WriteFile(staged, payload, 0o644))

	u := newLinuxUpdater(t, "https://xnc.invalid", t.TempDir(), "0.1.0")
	err := u.execInstaller(staged)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version mismatch")
	assert.Equal(t, 0, f.restarts, "no restart on rejected payload")
}

// TestLinuxUnpackGrantsExecBit：Windows bsdtar 打的制品二进制位为 0644，
// 编排侧须授予执行位再校验（真机升级演练发现的 EACCES）。
func TestLinuxUnpackGrantsExecBit(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	// 构造 0644 的 tarball（模拟 bsdtar 产物）。
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	script := "#!/bin/sh\necho 0.2.0\n"
	hdr := &tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}
	require.NoError(t, tw.WriteHeader(hdr))
	hdr = &tar.Header{Name: "bin/xnc-agent", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(script))}
	require.NoError(t, tw.WriteHeader(hdr))
	_, err := tw.Write([]byte(script))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	payload := buf.Bytes()
	sum := sha256.Sum256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	stateDir := t.TempDir()
	u := newLinuxUpdater(t, srv.URL, stateDir, "0.1.0")
	m := &SetupManifest{Version: "0.2.0", URL: "/", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(payload))}
	require.NoError(t, u.applyUpdate(context.Background(), m))
	st, err := os.Stat(filepath.Join(f.versions, "0.2.0", "bin", "xnc-agent"))
	require.NoError(t, err)
	assert.NotZero(t, st.Mode()&0o111, "installed binary must be executable")
	assert.Equal(t, 1, f.restarts)
}

// TestLinuxRollbackNoOpWhenStillAtFrom：失败发生在切链前（current 仍指
// from）→ 回滚为幂等 no-op（不重启、不报错），仅清 pending。
func TestLinuxRollbackNoOpWhenStillAtFrom(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	stateDir := t.TempDir()
	u := newLinuxUpdater(t, "https://xnc.invalid", stateDir, "0.1.0")
	p := &PendingUpdate{From: "0.1.0", To: "0.2.0",
		StartedAt: time.Now().UTC(), Deadline: time.Now().Add(15 * time.Minute).UTC()}
	require.NoError(t, SavePending(stateDir, p))
	require.NoError(t, u.Rollback(p, "installer failed: unpack rejected"))
	assert.Equal(t, 0, f.restarts, "no restart for no-op rollback")
	_, err := os.Stat(filepath.Join(stateDir, pendingName))
	assert.True(t, os.IsNotExist(err), "pending must be cleared")
}

func TestLinuxExtractRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3}
	require.NoError(t, tw.WriteHeader(hdr))
	_, err := tw.Write([]byte("bad"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	src := filepath.Join(t.TempDir(), "t.tar.gz")
	require.NoError(t, os.WriteFile(src, buf.Bytes(), 0o644))
	err = extractTarGz(src, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "escapes")
}

// TestLinuxWatchdogScriptGeneration 校验 watchdog.sh 落盘权限（0700）、纯 LF、
// 路径转义及关键回滚步骤（校验 pending → 解析 from → 检查目标二进制 →
// 原子切链 → 写 update-audit.json → 删 pending → systemctl restart）。
func TestLinuxWatchdogScriptGeneration(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	stateDir := filepath.Join(t.TempDir(), "state'dir")

	script, err := writeLinuxWatchdogScript(stateDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(stateDir, linuxWatchdogFile), script)

	st, err := os.Stat(script)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), st.Mode().Perm(), "watchdog.sh must be 0700")

	raw, err := os.ReadFile(script)
	require.NoError(t, err)
	body := string(raw)
	assert.True(t, strings.HasPrefix(body, "#!/bin/sh\n"), "POSIX sh shebang required")
	assert.NotContains(t, body, "\r", "watchdog.sh must use LF only")
	assert.Contains(t, body, "STATE_DIR='"+escapeSHSingleQuoted(stateDir)+"'")
	assert.Contains(t, body, "VERSIONS_DIR='"+f.versions+"'")
	assert.Contains(t, body, "CURRENT_LINK='"+filepath.Join(f.root, "current")+"'")
	assert.Contains(t, body, "update-pending.json")
	assert.Contains(t, body, "update-audit.json")
	assert.Contains(t, body, `"event":"update_rollback"`)
	assert.Contains(t, body, "mv -Tf")
	assert.Contains(t, body, `systemctl restart "$SERVICE_UNIT"`)
}

// TestLinuxRegisterWatchdogTaskArgs 校验 registerWatchdogTask 写入脚本并以
// 正确的 unit / 相对延迟秒数 / 脚本路径调用 systemdRunWatchdog；过去时间戳
// 收敛为至少 1s。
func TestLinuxRegisterWatchdogTaskArgs(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	stateDir := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	u := newLinuxUpdater(t, "https://xnc.invalid", stateDir, "0.1.0")
	u.now = func() time.Time { return base }

	require.NoError(t, u.registerWatchdogTask(base.Add(17*time.Minute)))
	require.Len(t, f.wdRegs, 1)
	assert.Equal(t, linuxWatchdogUnit, f.wdRegs[0].unit)
	assert.Equal(t, 17*60, f.wdRegs[0].delaySec)
	assert.Equal(t, filepath.Join(stateDir, linuxWatchdogFile), f.wdRegs[0].script)
	require.FileExists(t, f.wdRegs[0].script)

	// 触发时间已过 → delaySec 兜底为 1s（systemd-run --on-active 不接受 ≤0）。
	require.NoError(t, u.registerWatchdogTask(base.Add(-30*time.Second)))
	require.Len(t, f.wdRegs, 2)
	assert.Equal(t, 1, f.wdRegs[1].delaySec)
}

// TestLinuxRegisterWatchdogGracefulDegrade 无 systemd-run 或非 systemd 容器
// 环境下告警降级返回 nil（不阻断更新）；真实错误则原样返回。
func TestLinuxRegisterWatchdogGracefulDegrade(t *testing.T) {
	_ = newLinuxFixt(t, "0.1.0")
	stateDir := t.TempDir()
	u := newLinuxUpdater(t, "https://xnc.invalid", stateDir, "0.1.0")

	// 1. 找不到 systemd-run（exec.ErrNotFound）→ 优雅降级
	systemdRunWatchdog = func(string, int, string) error {
		return &exec.Error{Name: "systemd-run", Err: exec.ErrNotFound}
	}
	require.NoError(t, u.registerWatchdogTask(time.Now().Add(time.Minute)))

	// 2. 非 systemd 容器（D-Bus 不可用）→ 优雅降级
	systemdRunWatchdog = func(string, int, string) error {
		return errors.New("systemd-run xnc-rollback-watchdog: exit status 1: System has not been booted with systemd as init system")
	}
	require.NoError(t, u.registerWatchdogTask(time.Now().Add(time.Minute)))

	// 3. 真实失败（如权限错误）→ 向上报错
	systemdRunWatchdog = func(string, int, string) error {
		return errors.New("systemd-run xnc-rollback-watchdog: permission denied")
	}
	err := u.registerWatchdogTask(time.Now().Add(time.Minute))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission denied")
}

// TestLinuxDeleteWatchdogTaskCleanup 校验 deleteWatchdogTask 停止/重置瞬态单元、
// 删除 watchdog.sh，且重复调用幂等安全。
func TestLinuxDeleteWatchdogTaskCleanup(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	stateDir := t.TempDir()
	u := newLinuxUpdater(t, "https://xnc.invalid", stateDir, "0.1.0")

	require.NoError(t, u.registerWatchdogTask(time.Now().Add(5*time.Minute)))
	script := filepath.Join(stateDir, linuxWatchdogFile)
	require.FileExists(t, script)

	u.deleteWatchdogTask()
	assert.Equal(t, []string{linuxWatchdogUnit}, f.wdDeletes)
	_, err := os.Stat(script)
	assert.True(t, os.IsNotExist(err), "watchdog.sh must be removed")

	// 再次清理（脚本已不存在）：幂等不 panic。
	u.deleteWatchdogTask()
	assert.Equal(t, []string{linuxWatchdogUnit, linuxWatchdogUnit}, f.wdDeletes)
}

// TestLinuxWatchdogScriptExecution 在 Linux 上用真实 /bin/sh + 假 systemctl
// 端到端验证 watchdog.sh 的三条路径：无 pending 退出 0、pending 存活触发回滚
// 与延迟审计落盘、回滚目标缺失时保留 pending 供兜底重试。
func TestLinuxWatchdogScriptExecution(t *testing.T) {
	f := newLinuxFixt(t, "0.1.0")
	stateDir := t.TempDir()
	script, err := writeLinuxWatchdogScript(stateDir)
	require.NoError(t, err)

	// 构造假 systemctl 记录调用参数，不触碰真实系统服务。
	fakeBin := t.TempDir()
	callLog := filepath.Join(fakeBin, "systemctl.log")
	fakeSystemctl := "#!/bin/sh\necho \"$*\" >> '" + escapeSHSingleQuoted(callLog) + "'\n"
	require.NoError(t, os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(fakeSystemctl), 0o755))
	runScript := func() ([]byte, error) {
		cmd := exec.Command("/bin/sh", script)
		cmd.Env = append(os.Environ(), "PATH="+fakeBin+":"+os.Getenv("PATH"))
		return cmd.CombinedOutput()
	}

	// 1. 无 pending：静默退出 0，不触发 systemctl。
	out, err := runScript()
	require.NoError(t, err, "no-pending run output: %s", out)
	_, statErr := os.Stat(callLog)
	assert.True(t, os.IsNotExist(statErr), "systemctl must not run without pending")

	// 2. pending 存活且 current 指向坏版本 0.2.0：原子切回 0.1.0 + 写审计 + 删 pending + 重启服务。
	require.NoError(t, os.Remove(filepath.Join(f.root, "current")))
	require.NoError(t, os.Symlink(filepath.Join(f.versions, "0.2.0"), filepath.Join(f.root, "current")))
	require.NoError(t, SavePending(stateDir, &PendingUpdate{
		From:      "0.1.0",
		To:        "0.2.0",
		StartedAt: time.Now().UTC(),
		Deadline:  time.Now().Add(15 * time.Minute).UTC(),
	}))

	out, err = runScript()
	require.NoError(t, err, "rollback run output: %s", out)

	link, err := os.Readlink(filepath.Join(f.root, "current"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(f.versions, "0.1.0"), filepath.Clean(link))

	_, err = os.Stat(filepath.Join(stateDir, pendingName))
	assert.True(t, os.IsNotExist(err), "pending must be removed before restart")

	audit, ok := ConsumeAuditMarker(stateDir)
	require.True(t, ok, "deferred rollback audit must match updater.go schema")
	assert.Equal(t, proto.UpdateEventRollback, audit.Event)
	assert.Equal(t, "0.1.0", audit.From)
	assert.Equal(t, "0.2.0", audit.To)
	assert.Equal(t, "watchdog deadline exceeded", audit.Reason)

	scOut, err := os.ReadFile(callLog)
	require.NoError(t, err)
	assert.Equal(t, "restart "+xncServiceUnit, strings.TrimSpace(string(scOut)))

	// 3. 回滚目标版本目录缺失：退出非 0 且保留 pending（供 24h 兜底重试）。
	require.NoError(t, os.RemoveAll(filepath.Join(f.versions, "0.1.0")))
	require.NoError(t, SavePending(stateDir, &PendingUpdate{
		From:      "0.1.0",
		To:        "0.2.0",
		StartedAt: time.Now().UTC(),
		Deadline:  time.Now().Add(15 * time.Minute).UTC(),
	}))
	_, err = runScript()
	require.Error(t, err)
	require.FileExists(t, filepath.Join(stateDir, pendingName))
}
