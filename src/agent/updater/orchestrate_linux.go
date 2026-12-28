//go:build linux

// orchestrate_linux.go — Linux 平台实现：tar.gz 制品的在线升级编排。
// 与 install.sh 同构的版本目录模型：解包校验 → 落位 /opt/xnc/versions/<ver>
// → 原子切 current 符号链接 → systemctl restart（systemd 停本服务 = 旧
// agent 进程终结，execInstaller 不再返回——语义对齐 Windows 安装器停服）。
// 回滚双源：缓存/staging 的 from 版 tarball（Rollback 通用路径重装），
// 或 install.sh 保留的版本目录（rollbackFallback 切链即回滚，秒级）。
// 看门狗（三层兜底对齐 Windows spec §9.4）：
//   1. 外部瞬态定时器：systemd-run 注册 xnc-rollback-watchdog.timer，触发时执行
//      StateDir/watchdog.sh——若 update-pending.json 仍在，则校验 from 版本目录、
//      原子切回 current 链接、落延迟审计 update-audit.json、清 pending 并重启服务
//      （覆盖"新 agent 在 OnReady 前崩溃循环"的形态；无 systemd-run 环境告警降级）。
//   2. 进程级：systemd Restart=always。
//   3. 版本级：StartupPendingCheck（>24h 兜底/版本不一致）+ SelfCheck（OnReady 自检）。
package updater

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// linuxWatchdogUnit systemd 瞬态看门狗单元名（对应 .timer 与 .service）。
	linuxWatchdogUnit = "xnc-rollback-watchdog"
	// linuxWatchdogFile StateDir 内 Linux 看门狗 POSIX 脚本文件名。
	linuxWatchdogFile = "watchdog.sh"
)

// 布局常量（与 deploy/linux/install.sh 共同契约）。var 形态供测试注入。
var (
	xncInstallRoot = "/opt/xnc"
	xncVersionsDir = xncInstallRoot + "/versions"
	xncCurrentLink = xncInstallRoot + "/current"
	xncServiceUnit = "xnc-agent"
)

// systemctl 动作缝（测试注入；生产走 systemctl 二进制）。
var systemctlRestart = func() error {
	out, err := exec.Command("systemctl", "restart", xncServiceUnit).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl restart %s: %v: %s", xncServiceUnit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func systemctlActive() error {
	if err := exec.Command("systemctl", "is-active", "--quiet", xncServiceUnit).Run(); err != nil {
		return fmt.Errorf("service %s not active", xncServiceUnit)
	}
	return nil
}

// systemdRunWatchdog 调度一次性看门狗定时器缝（测试注入；生产走 systemd-run）。
// delaySec 为距触发的秒数（≥1），scriptPath 为 StateDir/watchdog.sh。
// 找不到 systemd-run（exec.ErrNotFound）或非 systemd 容器环境时由调用方告警降级。
var systemdRunWatchdog = func(unit string, delaySec int, scriptPath string) error {
	bin, err := exec.LookPath("systemd-run")
	if err != nil {
		return err
	}
	// 先清理同名残留瞬态单元，避免二次调度报 "Unit already exists"。
	_ = exec.Command("systemctl", "stop", unit+".timer", unit+".service").Run()
	_ = exec.Command("systemctl", "reset-failed", unit+".timer", unit+".service").Run()
	args := []string{
		"--unit=" + unit,
		fmt.Sprintf("--on-active=%ds", delaySec),
		"--timer-property=AccuracySec=5s",
		"/bin/sh",
		scriptPath,
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemd-run %s: %w: %s", unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// systemdDeleteWatchdog 停止并重置瞬态看门狗定时器与服务单元缝（测试注入；
// 生产走 systemctl）。
var systemdDeleteWatchdog = func(unit string) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return nil // 非 systemd 环境无单元可清
	}
	_ = exec.Command("systemctl", "stop", unit+".timer", unit+".service").Run()
	_ = exec.Command("systemctl", "reset-failed", unit+".timer", unit+".service").Run()
	return nil
}

// cacheInstallerName staging/缓存制品文件名（deploy/build-linux.ps1 产物名；
// dev 频道镜像 Windows 的 -dev 后缀约定）。
func cacheInstallerName(version, channel string) string {
	if channel == "dev" {
		return "xnc-linux-amd64-dev-" + version + ".tar.gz"
	}
	return "xnc-linux-amd64-" + version + ".tar.gz"
}

func installerSuffix() string       { return ".tar.gz" }
func manifestPlatformParam() string { return "&platform=linux" }

// samePath Linux：路径语义大小写敏感。
func samePath(a, b string) (bool, error) {
	return filepath.Clean(a) == filepath.Clean(b), nil
}

// platform 装配平台缝（含 Linux systemd-run 外部回滚看门狗）。
func (u *Updater) platform() {
	if u.execInstaller == nil {
		u.execInstaller = u.execTarballInstaller
	}
	if u.serviceHealthy == nil {
		u.serviceHealthy = systemctlActive
	}
	if u.registerWatchdogTask == nil {
		u.registerWatchdogTask = u.registerLinuxWatchdog
	}
	if u.deleteWatchdogTask == nil {
		u.deleteWatchdogTask = u.deleteLinuxWatchdog
	}
	if u.rollbackReady == nil {
		u.rollbackReady = versionDirRollbackReady
	}
	if u.rollbackFallback == nil {
		u.rollbackFallback = rollbackToVersionDir
	}
}

// linuxWatchdogScriptPath StateDir 内看门狗脚本完整路径。
func linuxWatchdogScriptPath(stateDir string) string {
	return filepath.Join(stateDir, linuxWatchdogFile)
}

// registerLinuxWatchdog 写入 StateDir/watchdog.sh（0700）并经 systemd-run 注册
// 一次性瞬态定时器。若宿主无 systemd-run（如非 systemd 容器），告警并优雅降级，
// 不阻断更新编排。
func (u *Updater) registerLinuxWatchdog(triggerAt time.Time) error {
	script, err := writeLinuxWatchdogScript(u.StateDir)
	if err != nil {
		return fmt.Errorf("write linux watchdog script: %w", err)
	}
	delay := triggerAt.Sub(u.clock())
	delaySec := int(delay.Round(time.Second) / time.Second)
	if delaySec < 1 {
		delaySec = 1
	}
	if err := systemdRunWatchdog(linuxWatchdogUnit, delaySec, script); err != nil {
		if isSystemdUnavailable(err) {
			u.log().Warn("update: systemd-run unavailable; continuing without external rollback watchdog",
				"unit", linuxWatchdogUnit, "err", err)
			return nil
		}
		return err
	}
	u.log().Info("update: linux rollback watchdog registered",
		"unit", linuxWatchdogUnit, "delaySec", delaySec, "script", script,
		"triggerAt", triggerAt.Format(time.RFC3339))
	return nil
}

// deleteLinuxWatchdog 停止/重置瞬态看门狗单元并删除 StateDir/watchdog.sh
// （清理失败仅记日志，不阻断自检收尾或回滚）。
func (u *Updater) deleteLinuxWatchdog() {
	if err := systemdDeleteWatchdog(linuxWatchdogUnit); err != nil {
		u.log().Warn("update: linux watchdog delete failed (non-fatal)",
			"unit", linuxWatchdogUnit, "err", err)
	}
	if u.StateDir == "" {
		return
	}
	script := linuxWatchdogScriptPath(u.StateDir)
	if err := os.Remove(script); err != nil && !errors.Is(err, os.ErrNotExist) {
		u.log().Warn("update: remove linux watchdog script failed (non-fatal)",
			"script", script, "err", err)
	}
}

// isSystemdUnavailable 判断错误是否属于无 systemd / 非 systemd 容器环境。
func isSystemdUnavailable(err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "system has not been booted with systemd") ||
		strings.Contains(msg, "failed to connect to bus") ||
		strings.Contains(msg, "failed to connect to system scope bus")
}

// writeLinuxWatchdogScript 原子写入 POSIX /bin/sh 回滚看门狗脚本（权限 0700，
// 强制 LF 行尾以防跨平台编码问题）。
func writeLinuxWatchdogScript(stateDir string) (string, error) {
	script := linuxWatchdogScriptPath(stateDir)
	content := renderLinuxWatchdogScript(stateDir, xncVersionsDir, xncCurrentLink, xncServiceUnit)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(stateDir, linuxWatchdogFile+".tmp-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Chmod(0o700); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := os.Rename(tmpName, script); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return script, nil
}

// renderLinuxWatchdogScript 生成纯 POSIX /bin/sh 回滚看门狗脚本：
// 1. 若 update-pending.json 已清除（新 agent 自检通过），直接退出 0；
// 2. 从 update-pending.json 解析 from / to 版本；
// 3. 校验 versions/<from>/bin/xnc-agent（或 versions/<from>/xnc-agent）存在；
// 4. 原子切换 current 符号链接回 versions/<from>；
// 5. 原子写入延迟回滚审计 update-audit.json（与 updater.go auditName 同构）；
// 6. 删除 update-pending.json（防旧版重启后二次回滚）；
// 7. 执行 systemctl restart xnc-agent。
func renderLinuxWatchdogScript(stateDir, versionsDir, currentLink, serviceUnit string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("set -eu\n\n")
	b.WriteString("STATE_DIR='" + escapeSHSingleQuoted(stateDir) + "'\n")
	b.WriteString("VERSIONS_DIR='" + escapeSHSingleQuoted(versionsDir) + "'\n")
	b.WriteString("CURRENT_LINK='" + escapeSHSingleQuoted(currentLink) + "'\n")
	b.WriteString("SERVICE_UNIT='" + escapeSHSingleQuoted(serviceUnit) + "'\n")
	b.WriteString("PENDING=\"$STATE_DIR/" + pendingName + "\"\n")
	b.WriteString("AUDIT=\"$STATE_DIR/" + auditName + "\"\n")
	b.WriteString("LOG=\"$STATE_DIR/watchdog.log\"\n\n")
	b.WriteString("log() {\n")
	b.WriteString("    printf '%s %s\\n' \"$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo now)\" \"$*\" >> \"$LOG\" 2>/dev/null || true\n")
	b.WriteString("}\n\n")
	b.WriteString("if [ ! -f \"$PENDING\" ]; then\n")
	b.WriteString("    log 'watchdog: no pending marker; nothing to do'\n")
	b.WriteString("    exit 0\n")
	b.WriteString("fi\n\n")
	b.WriteString("parse_json_str() {\n")
	b.WriteString("    key=\"$1\"\n")
	b.WriteString("    tr '\\n\\r' '  ' < \"$PENDING\" | sed -n 's/.*\"'\"$key\"'\"[[:space:]]*:[[:space:]]*\"\\([^\"]*\\)\".*/\\1/p'\n")
	b.WriteString("}\n\n")
	b.WriteString("FROM_VER=\"$(parse_json_str from)\"\n")
	b.WriteString("TO_VER=\"$(parse_json_str to)\"\n")
	b.WriteString("case \"$FROM_VER\" in\n")
	b.WriteString("    ''|'.'|'..'|*/*|*\\\\*|*\\\"*)\n")
	b.WriteString("        log \"watchdog: invalid from version in pending: $FROM_VER\"\n")
	b.WriteString("        exit 1\n")
	b.WriteString("        ;;\n")
	b.WriteString("esac\n")
	b.WriteString("TO_VER=\"$(printf '%s' \"$TO_VER\" | tr -d '\"\\\\')\"\n\n")
	b.WriteString("TARGET_DIR=\"$VERSIONS_DIR/$FROM_VER\"\n")
	b.WriteString("if [ ! -f \"$TARGET_DIR/bin/xnc-agent\" ] && [ ! -f \"$TARGET_DIR/xnc-agent\" ]; then\n")
	b.WriteString("    log \"watchdog: rollback target missing for $FROM_VER ($TARGET_DIR); keeping pending for backstop retry\"\n")
	b.WriteString("    exit 1\n")
	b.WriteString("fi\n\n")
	b.WriteString("log \"watchdog: pending survived; rolling back $TO_VER -> $FROM_VER\"\n")
	b.WriteString("TMP_LINK=\"${CURRENT_LINK}.watchdog.$$\"\n")
	b.WriteString("rm -f \"$TMP_LINK\"\n")
	b.WriteString("ln -s \"$TARGET_DIR\" \"$TMP_LINK\"\n")
	b.WriteString("if ! mv -Tf \"$TMP_LINK\" \"$CURRENT_LINK\" 2>/dev/null; then\n")
	b.WriteString("    rm -f \"$TMP_LINK\"\n")
	b.WriteString("    ln -sfn \"$TARGET_DIR\" \"$CURRENT_LINK\"\n")
	b.WriteString("fi\n\n")
	b.WriteString("AUDIT_TMP=\"${AUDIT}.tmp.$$\"\n")
	b.WriteString("printf '{\"event\":\"update_rollback\",\"from\":\"%s\",\"to\":\"%s\",\"reason\":\"watchdog deadline exceeded\"}\\n' \"$FROM_VER\" \"$TO_VER\" > \"$AUDIT_TMP\"\n")
	b.WriteString("mv -f \"$AUDIT_TMP\" \"$AUDIT\"\n\n")
	b.WriteString("rm -f \"$PENDING\"\n")
	b.WriteString("log \"watchdog: switched current to $TARGET_DIR; restarting $SERVICE_UNIT\"\n")
	b.WriteString("systemctl restart \"$SERVICE_UNIT\"\n")
	return b.String()
}

// escapeSHSingleQuoted POSIX sh 单引号字符串转义（' → '\''）。
func escapeSHSingleQuoted(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

// versionFromInstallerName 从缓存文件名提取版本（xnc-linux-amd64[-dev]-<ver>.tar.gz）。
func versionFromInstallerName(name string) string {
	s := strings.TrimSuffix(name, ".tar.gz")
	for _, p := range []string{"xnc-linux-amd64-dev-", "xnc-linux-amd64-"} {
		if v, ok := strings.CutPrefix(s, p); ok {
			return v
		}
	}
	return s
}

// execTarballInstaller 解包 staged tar.gz → 校验 agent 二进制自报版本 →
// 落位版本目录 → 原子切 current → systemctl restart。
func (u *Updater) execTarballInstaller(staged string) error {
	version := versionFromInstallerName(filepath.Base(staged))
	if version == "" {
		return fmt.Errorf("cannot derive version from %q", filepath.Base(staged))
	}
	if err := os.MkdirAll(xncVersionsDir, 0o755); err != nil {
		return err
	}
	// 解包目标在 versions 同层（同文件系统保证 rename 原子性）。
	unpack, err := os.MkdirTemp(xncVersionsDir, ".unpack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(unpack)
	if err := extractTarGz(staged, unpack); err != nil {
		return err
	}
	// 制品内可执行位不可信（Windows bsdtar 打包落 0644；install.sh 侧有
	// 同款 chmod）：统一给 bin/ 常规文件授予执行位再校验，否则 --version
	// fork/exec 直接 EACCES（2026-10-12 真机升级演练发现）。
	if err := ensureBinExec(unpack); err != nil {
		return err
	}
	// 制品校验：bin/xnc-agent 存在、可执行、自报版本与文件名一致
	// （sha256 已在 applyUpdate 校验，这里挡"包对了内容错"的发布事故）。
	agentBin := filepath.Join(unpack, "bin", "xnc-agent")
	out, err := exec.Command(agentBin, "--version").Output()
	if err != nil {
		return fmt.Errorf("verify %s --version: %w", agentBin, err)
	}
	if got := strings.TrimSpace(string(out)); got != version {
		return fmt.Errorf("payload version mismatch: name=%s binary reports %q", version, got)
	}
	// 原子落位 + 切链（临时链接 rename 覆盖，current 永不悬空）。
	dest := filepath.Join(xncVersionsDir, version)
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.Rename(unpack, dest); err != nil {
		return err
	}
	tmpLink := xncCurrentLink + ".new"
	_ = os.Remove(tmpLink)
	if err := os.Symlink(dest, tmpLink); err != nil {
		return err
	}
	if err := os.Rename(tmpLink, xncCurrentLink); err != nil {
		return err
	}
	pruneOldVersionDirs(version)
	u.log().Info("update: switched current symlink", "version", version, "dest", dest)
	// systemd 重启 = 本进程被停（不返回）；无 systemd/测试注入时正常返回。
	return systemctlRestart()
}

// pruneOldVersionDirs 按语义版本序保留当前版 + 最近 2 个旧版，避免版本目录无限增长。
func pruneOldVersionDirs(keepCurrent string) {
	entries, err := os.ReadDir(xncVersionsDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == keepCurrent {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Slice(names, func(i, j int) bool {
		return CompareVersions(names[i], names[j]) > 0
	})
	for i := 2; i < len(names); i++ {
		_ = os.RemoveAll(filepath.Join(xncVersionsDir, names[i]))
	}
}

// extractTarGz 平铺解包（路径穿越防护：拒绝绝对路径与 ".." 段；保留可执行位）。
func extractTarGz(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("tar: %w", err)
		}
		clean := filepath.Clean(hdr.Name)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("tar entry escapes target dir: %q", hdr.Name)
		}
		target := filepath.Join(dst, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&0o777); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			if err := writeTarFile(target, tr, mode); err != nil {
				return err
			}
		default:
			// 符号链接等：制品只含常规文件与目录，其余拒绝（防逃逸面）。
			return fmt.Errorf("tar entry type unsupported: %q (type %c)", hdr.Name, hdr.Typeflag)
		}
	}
}

func writeTarFile(target string, r io.Reader, mode os.FileMode) error {
	tmp := target + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// versionDirRollbackReady：from 版目录在且含可用 agent 即就绪——升级后
// current 切向新版本，from 目录天然成为回退源（升级前 current 指向 from
// 属正常形态，不得据此排除）；from 目录已被修剪时退化为"存在其它可用
// 版本目录"。
func versionDirRollbackReady(from string) bool {
	if _, err := os.Stat(filepath.Join(xncVersionsDir, from, "bin", "xnc-agent")); err == nil {
		return true
	}
	_, err := candidateVersionDir(from)
	return err == nil
}

// candidateVersionDir 选回退目录：优先 from 版目录（上次升级的来源），
// 否则版本序最新的其它目录。
func candidateVersionDir(from string) (string, error) {
	entries, err := os.ReadDir(xncVersionsDir)
	if err != nil {
		return "", err
	}
	cur, _ := filepath.EvalSymlinks(xncCurrentLink)
	var names []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(xncVersionsDir, e.Name())
		if cur != "" && p == cur {
			continue // current 指向的不算回退源
		}
		if _, serr := os.Stat(filepath.Join(p, "bin", "xnc-agent")); serr != nil {
			continue // 跳过残缺无可执行文件的目录
		}
		names = append(names, e.Name())
	}
	if len(names) == 0 {
		return "", fmt.Errorf("no previous version dir under %s", xncVersionsDir)
	}
	if _, err := os.Stat(filepath.Join(xncVersionsDir, from, "bin", "xnc-agent")); err == nil {
		return filepath.Join(xncVersionsDir, from), nil
	}
	sort.Slice(names, func(i, j int) bool {
		return CompareVersions(names[i], names[j]) > 0
	})
	return filepath.Join(xncVersionsDir, names[0]), nil
}

// rollbackToVersionDir 回滚 = current 切回旧版本目录 + 重启（秒级，
// 与 install.sh 手工回滚同一动作）。失败发生在切链**之前**（解包/校验
// 阶段，current 仍指向 from 目录）时系统本就在 from 版本——幂等 no-op。
func rollbackToVersionDir(from string) error {
	if cur, err := filepath.EvalSymlinks(xncCurrentLink); err == nil &&
		cur == filepath.Join(xncVersionsDir, from) {
		return nil // 未切链形态：无事可做（调用方已完成 pending 清理）
	}
	dir, err := candidateVersionDir(from)
	if err != nil {
		return err
	}
	tmpLink := xncCurrentLink + ".rollback"
	_ = os.Remove(tmpLink)
	if err := os.Symlink(dir, tmpLink); err != nil {
		return err
	}
	if err := os.Rename(tmpLink, xncCurrentLink); err != nil {
		return err
	}
	return systemctlRestart()
}

// ensureBinExec 授予 bin/ 下常规文件执行位（0644 → 0755；已有执行位的
// 保持原样）。
func ensureBinExec(dir string) error {
	return filepath.Walk(filepath.Join(dir, "bin"), func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || info.Mode()&0o111 != 0 {
			return nil
		}
		return os.Chmod(p, info.Mode().Perm()|0o755)
	})
}
