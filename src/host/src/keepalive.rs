//! 显示器与系统防休眠保活（RAII）。
//!
//! 物理显示器在 RTV 会话期间熄屏会导致 DXGI 桌面复制停止产帧（黑屏/近零
//! 流量直至空闲超时）；反过来，无 viewer 时常驻保活又会阻止节点正常熄屏
//! 省电。本模块按活跃 viewer 数（`0 <-> >0`）管理线程级执行状态：
//! - `0 -> >0`：设置 `ES_CONTINUOUS | ES_DISPLAY_REQUIRED | ES_SYSTEM_REQUIRED`
//! - `>0 -> 0`：恢复 `ES_CONTINUOUS`（释放防休眠持有，节点恢复正常休眠）
//! - `Drop`：若退出时仍持有保活，显式恢复 `ES_CONTINUOUS`
//!
//! 注意：`SetThreadExecutionState` 是线程级状态，必须在采集主线程创建并驱动。

/// Win32 EXECUTION_STATE 标志常量（与 `winapi::um::winnt` 一致；非 Windows
/// 平台及纯 Rust 单测同样可直接引用）。
pub const ES_SYSTEM_REQUIRED: u32 = 0x0000_0001;
pub const ES_DISPLAY_REQUIRED: u32 = 0x0000_0002;
pub const ES_CONTINUOUS: u32 = 0x8000_0000;

/// 有活跃 viewer 时的保活掩码：持续阻止物理显示器熄屏与系统进入睡眠。
pub const ACTIVE_FLAGS: u32 = ES_CONTINUOUS | ES_DISPLAY_REQUIRED | ES_SYSTEM_REQUIRED;

/// 释放保活时的掩码：清除持续保活标志，允许系统按既有电源策略休眠。
pub const IDLE_FLAGS: u32 = ES_CONTINUOUS;

#[cfg(windows)]
fn set_execution_state(flags: u32) -> bool {
    // 编译期核对常量与 winapi::um::winnt 一致，避免标志位漂移。
    const _: () = {
        assert!(ES_CONTINUOUS == winapi::um::winnt::ES_CONTINUOUS);
        assert!(ES_DISPLAY_REQUIRED == winapi::um::winnt::ES_DISPLAY_REQUIRED);
        assert!(ES_SYSTEM_REQUIRED == winapi::um::winnt::ES_SYSTEM_REQUIRED);
    };
    // Win32 SetThreadExecutionState 成功返回先前的 EXECUTION_STATE（非 0），失败返回 0。
    unsafe { winapi::um::winbase::SetThreadExecutionState(flags) != 0 }
}

#[cfg(not(windows))]
fn set_execution_state(_flags: u32) -> bool {
    true
}

/// 单次唤醒显示器（不带 `ES_CONTINUOUS`，仅重置空闲计时器，不持久化锁屏态）。
/// 用于无活跃输出时的瞬时上电探测，避免在无 viewer 时意外常驻保活。
pub fn wake_display_once() {
    let _ = set_execution_state(ES_DISPLAY_REQUIRED | ES_SYSTEM_REQUIRED);
}

/// 显示器防休眠 RAII 守卫。
///
/// 仅在活跃 viewer 数跨越 `0 <-> >0` 边界时调用底层执行状态 API，避免每帧
/// 重复 syscall；对象析构（`Drop`）时若仍处于保活态则自动恢复 `ES_CONTINUOUS`。
pub struct DisplayKeepalive<F = fn(u32) -> bool>
where
    F: FnMut(u32) -> bool,
{
    active: bool,
    apply: F,
}

impl DisplayKeepalive<fn(u32) -> bool> {
    pub fn new() -> Self {
        Self::with_backend(set_execution_state)
    }
}

impl Default for DisplayKeepalive<fn(u32) -> bool> {
    fn default() -> Self {
        Self::new()
    }
}

impl<F: FnMut(u32) -> bool> DisplayKeepalive<F> {
    /// 注入底层执行状态回调（供单测验证精确状态转换，不改宿主机电源态）。
    pub fn with_backend(apply: F) -> Self {
        Self {
            active: false,
            apply,
        }
    }

    /// 当前是否正持有显示器防休眠保活。
    pub fn is_active(&self) -> bool {
        self.active
    }

    /// 按当前活跃 viewer 数同步保活态：
    /// - `0 -> >0`：开启保活（`ACTIVE_FLAGS`）
    /// - `>0 -> 0`：释放保活（`IDLE_FLAGS`）
    /// - 同侧变化（如 `0 -> 0`、`1 -> 2`、`2 -> 1`）：幂等无操作
    pub fn sync(&mut self, viewers: usize) {
        let want = viewers > 0;
        if want == self.active {
            return;
        }
        if want {
            if (self.apply)(ACTIVE_FLAGS) {
                self.active = true;
                tracing::info!(viewers, "display sleep keepalive enabled");
            } else {
                tracing::warn!(viewers, "SetThreadExecutionState(enable) failed");
            }
        } else {
            let ok = (self.apply)(IDLE_FLAGS);
            // 即便 API 报失败也清本地标记，避免卡死在 active=true；若后续 viewer
            // 再次进入会重新调用 enable。
            self.active = false;
            if ok {
                tracing::info!("display sleep keepalive cleared");
            } else {
                tracing::warn!("SetThreadExecutionState(clear) failed");
            }
        }
    }

    /// 显式释放保活（幂等）。
    #[allow(dead_code)]
    pub fn clear(&mut self) {
        self.sync(0);
    }
}

impl<F: FnMut(u32) -> bool> Drop for DisplayKeepalive<F> {
    fn drop(&mut self) {
        if self.active {
            let ok = (self.apply)(IDLE_FLAGS);
            self.active = false;
            if ok {
                tracing::info!("display sleep keepalive cleared on drop");
            } else {
                tracing::warn!("SetThreadExecutionState(clear) failed on drop");
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::RefCell;
    use std::rc::Rc;

    #[test]
    fn transitions_only_on_zero_boundary() {
        let calls: Rc<RefCell<Vec<u32>>> = Rc::new(RefCell::new(Vec::new()));
        let log = calls.clone();
        {
            let mut ka = DisplayKeepalive::with_backend(move |flags| {
                log.borrow_mut().push(flags);
                true
            });
            assert!(!ka.is_active());

            // 0 -> 0：无操作
            ka.sync(0);
            assert!(!ka.is_active());
            assert!(calls.borrow().is_empty());

            // 0 -> 1：启用保活
            ka.sync(1);
            assert!(ka.is_active());
            assert_eq!(*calls.borrow(), vec![ACTIVE_FLAGS]);

            // 1 -> 2 -> 1：同侧变化不重复触发
            ka.sync(2);
            ka.sync(1);
            assert!(ka.is_active());
            assert_eq!(*calls.borrow(), vec![ACTIVE_FLAGS]);

            // 1 -> 0：释放保活
            ka.sync(0);
            assert!(!ka.is_active());
            assert_eq!(*calls.borrow(), vec![ACTIVE_FLAGS, IDLE_FLAGS]);

            // 0 -> 0：幂等无操作
            ka.sync(0);
            assert_eq!(*calls.borrow(), vec![ACTIVE_FLAGS, IDLE_FLAGS]);

            // 再次进入会话并退出
            ka.sync(3);
            assert!(ka.is_active());
            ka.clear();
            assert!(!ka.is_active());
            assert_eq!(
                *calls.borrow(),
                vec![ACTIVE_FLAGS, IDLE_FLAGS, ACTIVE_FLAGS, IDLE_FLAGS]
            );
        }
        // 已释放状态下 drop 不再额外调用
        assert_eq!(
            *calls.borrow(),
            vec![ACTIVE_FLAGS, IDLE_FLAGS, ACTIVE_FLAGS, IDLE_FLAGS]
        );
    }

    #[test]
    fn drop_clears_active_keepalive() {
        let calls: Rc<RefCell<Vec<u32>>> = Rc::new(RefCell::new(Vec::new()));
        let log = calls.clone();
        {
            let mut ka = DisplayKeepalive::with_backend(move |flags| {
                log.borrow_mut().push(flags);
                true
            });
            ka.sync(1);
            assert!(ka.is_active());
            assert_eq!(*calls.borrow(), vec![ACTIVE_FLAGS]);
        }
        // 离开作用域自动恢复 ES_CONTINUOUS
        assert_eq!(*calls.borrow(), vec![ACTIVE_FLAGS, IDLE_FLAGS]);
    }

    #[test]
    fn drop_while_inactive_is_noop() {
        let calls: Rc<RefCell<Vec<u32>>> = Rc::new(RefCell::new(Vec::new()));
        let log = calls.clone();
        {
            let ka = DisplayKeepalive::with_backend(move |flags| {
                log.borrow_mut().push(flags);
                true
            });
            assert!(!ka.is_active());
        }
        assert!(calls.borrow().is_empty());
    }

    #[test]
    fn enable_failure_retries_on_next_sync() {
        let calls: Rc<RefCell<Vec<u32>>> = Rc::new(RefCell::new(Vec::new()));
        let log = calls.clone();
        let mut attempt = 0usize;
        {
            let mut ka = DisplayKeepalive::with_backend(move |flags| {
                log.borrow_mut().push(flags);
                attempt += 1;
                attempt > 1 // 第一次失败，后续成功
            });
            ka.sync(1);
            assert!(!ka.is_active(), "failed enable must not mark active");
            ka.sync(1);
            assert!(ka.is_active(), "subsequent sync must retry and succeed");
        }
        assert_eq!(
            *calls.borrow(),
            vec![ACTIVE_FLAGS, ACTIVE_FLAGS, IDLE_FLAGS]
        );
    }

    #[test]
    fn real_backend_smoke_and_drop() {
        let mut ka = DisplayKeepalive::new();
        assert!(!ka.is_active());
        ka.sync(1);
        assert!(ka.is_active());
        // Drop 自动恢复 ES_CONTINUOUS，不留持久保活态
        drop(ka);
    }
}
