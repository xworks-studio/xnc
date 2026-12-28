//! XNC 桌面采集端入口（xnc-host）。
//!
//! 线程模型（对应研究报告中的 Sunshine video.cpp 结构）：
//! - 主线程 = 采集+编码循环（frame pacing，`critical` 越权不设，保持系统友好）
//! - tokio 运行时：QUIC 传输 / 控制分发 / QoS(3s) / 统计日志(1s)
//!
//! 采集→编码→组帧→FEC→pacing 发送的数据流：
//!   ScreenCapturer(BGRA+光标) → VideoEncoder(NV12→H.264) → framing::build_packets
//!   → Shared::media_send → 令牌桶 → QUIC datagram → server 扇出
//!
//! 配置源（XNC 集成缝）：`--stdin-config` 时从 stdin 读 JSON（xnc-core spawn 时
//! 写入，endpoint/token 经管道传递、绝不进 argv）；CLI 参数仅作本地调试与
//! 未提供字段的回退。密钥纪律：token 只出现在 stdin 配置与 TLS/hello 载荷，
//! 不入任何日志与 tracing 字段。

mod capture;
mod clipboard;
mod desktop;
mod encoder;
mod framing;
mod input;
mod keepalive;
mod keymap;
mod qos;
mod rs;
mod shared;
mod stats;
mod transport;

use std::net::{SocketAddr, ToSocketAddrs};
use std::sync::atomic::Ordering;
use std::sync::Arc;
use std::time::{Duration, Instant};

use anyhow::{Context, Result};
use clap::Parser;

use capture::{CaptureOutcome, ScreenCapturer};
use encoder::VideoEncoder;
use shared::{ControlMsg, EncoderMeta, Shared};

/// 五进制版本同源注入:installer/build.ps1 在 cargo build 前设
/// XNC_HOST_VERSION 环境变量(build.rs 有 rerun-if-env-changed,版本变更
/// 不会命中陈旧缓存);缺省 0.0.0-dev 标识未走安装器构建的开发产物。
/// Cargo.toml 的 0.1.0 无产品语义,不再引用。
fn host_version() -> &'static str {
    // 空串按未注入处理（XNC_HOST_VERSION= 形态），防御开发环境的半配置。
    match option_env!("XNC_HOST_VERSION") {
        Some(v) if !v.is_empty() => v,
        _ => "0.0.0-dev",
    }
}

#[derive(Parser, Debug)]
#[command(about = "XNC desktop host: capture + encode + FEC + QUIC")]
struct Args {
    /// 打印版本号并退出（构建管线五进制版本同源校验用）
    #[arg(long)]
    version: bool,
    /// 中转服务器 QUIC 地址（host leg，UDP）。本地调试用；生产经 stdin 配置下发
    #[arg(long)]
    server: Option<String>,
    /// TLS SNI/证书校验名；缺省取 endpoint 的 host 部分
    #[arg(long)]
    server_name: Option<String>,
    /// 节点标识（本地调试缺省 debug-node；生产经 stdin 配置下发）
    #[arg(long)]
    node_id: Option<String>,
    /// HostToken（本地调试可省；生产经 stdin 配置下发，绝不入 argv）
    #[arg(long)]
    token: Option<String>,
    #[arg(long, default_value_t = 30)]
    fps: i32,
    #[arg(long, default_value_t = 15000)]
    bitrate_kbps: i32,
    /// FEC 百分比（初始值，QoS 可动态调节）
    #[arg(long, default_value_t = 20)]
    fec: u8,
    /// 显示器序号（usize::MAX = 跟随主屏）。默认跟随主屏：拓扑切换时
    /// Windows 把当前激活屏标记为 primary，采集源随重建自动跟随——
    /// 盒盖建虚拟屏/开盖回归物理屏的双向切换都靠它（2026-09-11）。
    #[arg(long, default_value_t = usize::MAX)]
    display: usize,
    /// 编码宽度上限（等比降采样；0 = 原生分辨率）。默认 1920：原生 2K/4K
    /// 源的 IDR 数百 KB 会冲垮浏览器新 QUIC 连接的初始拥塞窗口（首帧
    /// 等待数十秒，生产实测），对齐旧栈 --max-w 语义。
    #[arg(long, default_value_t = 1920)]
    max_w: usize,
    /// 发送端整流速率上限（kbps）
    #[arg(long, default_value_t = 50000)]
    send_kbps: u32,
    /// 把光标合成进视频流（调试用；生产默认关闭——web 端本地十字准星
    /// 渲染，流内光标只会带来重编码churn与 GDI 双影）
    #[arg(long, default_value_t = false)]
    cursor: bool,
    /// 强制指定编码器名（如 h264_qsv / libx264），跳过自动探测
    #[arg(long)]
    encoder: Option<String>,
    /// 日志文件（追加写；xnc-core 传 ProgramData\XNC\logs\xnc-host.log）
    #[arg(long)]
    log_file: Option<String>,
    /// 从 stdin 读 JSON 配置（xnc-core spawn 契约：JSON + EOF）
    #[arg(long, default_value_t = false)]
    stdin_config: bool,
    /// 跳过服务端证书校验（仅本地调试自签 dev server；生产绝不使用）
    #[arg(long, default_value_t = false)]
    tls_insecure: bool,
}

/// stdin 配置（xnc-core → xnc-host 的 spawn 契约载荷）。
/// 字段与 agent/desktop 会话参数对齐（见 server 侧 DesktopParams）。
#[derive(serde::Deserialize, Default, Debug)]
struct StdinConfig {
    endpoint: Option<String>,
    #[serde(rename = "serverName")]
    server_name: Option<String>,
    #[serde(rename = "nodeId")]
    node_id: Option<String>,
    token: Option<String>,
    fps: Option<i32>,
    #[serde(rename = "bitrateKbps")]
    bitrate_kbps: Option<i32>,
    #[serde(default)]
    fec: Option<u8>,
    display: Option<usize>,
    #[serde(rename = "sendKbps")]
    send_kbps: Option<u32>,
    #[serde(default, rename = "maxWidth")]
    max_width: Option<usize>,
    #[serde(rename = "logFile")]
    log_file: Option<String>,
    #[serde(default, rename = "tlsInsecure")]
    tls_insecure: Option<bool>,
    /// relay 自签证书钉扎指纹（纯 IP relay 形态，64 位 hex，证书 DER 的
    /// SHA-256）；缺省 = 标准 Web PKI（系统根校验）。
    #[serde(default, rename = "certSha256")]
    cert_sha256: Option<String>,
}

/// 解析后的有效配置（stdin 优先，CLI 回退）。
struct RunConfig {
    endpoint: SocketAddr,
    max_w: usize,
    server_name: String,
    node_id: String,
    token: String,
    fps: i32,
    bitrate_kbps: i32,
    fec: u8,
    send_kbps: u32,
    log_file: Option<String>,
    tls_insecure: bool,
    // relay 自签证书钉扎指纹（Some = 钉扎校验，None = 系统根校验）
    cert_sha256: Option<String>,
    // 仅 CLI 的调试旋钮
    display: usize,
    cursor: bool,
    encoder: Option<String>,
}

fn resolve_config(args: &Args) -> Result<RunConfig> {
    let stdin_cfg = if args.stdin_config {
        let mut buf = String::new();
        std::io::Read::read_to_string(&mut std::io::stdin(), &mut buf)
            .context("read stdin config")?;
        serde_json::from_str(&buf).context("parse stdin config json")?
    } else {
        StdinConfig::default()
    };

    let endpoint_str = stdin_cfg
        .endpoint
        .clone()
        .or_else(|| args.server.clone())
        .context("server endpoint required (--server or stdin config)")?;
    // endpoint 允许 host:port 域名形态（生产 = xnc.app:4433）——SocketAddr::
    // parse 只认 IP 字面量，先经 getaddrinfo 解析（IP 字面量同样命中）。
    let endpoint: SocketAddr = endpoint_str
        .to_socket_addrs()
        .context("server addr resolve")?
        .next()
        .context("server addr resolved empty")?;
    let server_name = stdin_cfg
        .server_name
        .clone()
        .or_else(|| args.server_name.clone())
        .unwrap_or_else(|| {
            endpoint_str
                .rsplit_once(':')
                .map(|(h, _)| h.to_string())
                .unwrap_or_else(|| endpoint_str.clone())
        });
    Ok(RunConfig {
        endpoint,
        server_name,
        node_id: stdin_cfg
            .node_id
            .or_else(|| args.node_id.clone())
            .unwrap_or_else(|| "debug-node".into()),
        token: stdin_cfg.token.or_else(|| args.token.clone()).unwrap_or_default(),
        fps: stdin_cfg.fps.unwrap_or(args.fps).clamp(1, 120),
        bitrate_kbps: stdin_cfg
            .bitrate_kbps
            .unwrap_or(args.bitrate_kbps)
            .clamp(200, 100_000),
        fec: stdin_cfg.fec.unwrap_or(args.fec).min(60),
        send_kbps: stdin_cfg
            .send_kbps
            .unwrap_or(args.send_kbps)
            .clamp(500, 200_000),
        log_file: stdin_cfg.log_file.or_else(|| args.log_file.clone()),
        tls_insecure: stdin_cfg.tls_insecure.unwrap_or(args.tls_insecure),
        cert_sha256: stdin_cfg.cert_sha256,
        display: stdin_cfg.display.unwrap_or(args.display),
        max_w: stdin_cfg.max_width.unwrap_or(args.max_w),
        cursor: args.cursor,
        encoder: args.encoder.clone(),
    })
}

fn main() -> Result<()> {
    let args = Args::parse();
    // --version 早退:构建管线(installer/build.ps1)用它做五进制版本同源
    // 校验;打印且仅打印版本号,输出被 Trim 后与打包版本比对。
    if args.version {
        println!("{}", host_version());
        return Ok(());
    }
    let cfg = resolve_config(&args)?;
    init_tracing(cfg.log_file.as_deref())?;

    tracing::info!(
        version = host_version(),
        endpoint = %cfg.endpoint,
        server_name = %cfg.server_name,
        node_id = %cfg.node_id,
        has_token = !cfg.token.is_empty(),
        fps = cfg.fps,
        bitrate_kbps = cfg.bitrate_kbps,
        fec = cfg.fec,
        "xnc-host starting"
    );
    if cfg.tls_insecure {
        tracing::warn!("TLS certificate verification DISABLED (debug only)");
    } else if cfg.cert_sha256.is_some() {
        // 钉扎模式（指纹本身非机密；绝不打印 token 等其余配置内容）
        tracing::info!("TLS relay certificate pinning enabled (certSha256)");
    }

    let shared = Arc::new(Shared::new(
        cfg.node_id.clone(),
        cfg.token.clone(),
        cfg.fps,
        cfg.bitrate_kbps,
        cfg.fec,
    ));

    // 剪贴板同步（进程级：worker 线程 + 轮询状态；pipeline 重启不重建）
    clipboard::init(shared.clone());

    let rt = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .context("tokio runtime")?;

    // 传输任务
    {
        let shared = shared.clone();
        let endpoint = cfg.endpoint;
        let server_name = cfg.server_name.clone();
        let send_kbps = cfg.send_kbps;
        let tls_insecure = cfg.tls_insecure;
        let cert_sha256 = cfg.cert_sha256.clone();
        rt.spawn(async move {
            if let Err(e) = transport::run(
                shared,
                endpoint,
                &server_name,
                send_kbps,
                tls_insecure,
                cert_sha256.as_deref(),
            )
            .await
            {
                tracing::error!(?e, "transport task exited");
                std::process::exit(2);
            }
        });
    }
    // QoS 任务（3s 窗口）
    {
        let shared = shared.clone();
        rt.spawn(async move {
            let mut qos = qos::QosController::new();
            loop {
                tokio::time::sleep(Duration::from_millis(500)).await;
                qos.evaluate(&shared);
            }
        });
    }
    // 统计任务（1s 日志）
    {
        let shared = shared.clone();
        rt.spawn(async move {
            loop {
                tokio::time::sleep(Duration::from_secs(1)).await;
                let enc = shared
                    .encoder_meta()
                    .map(|m| m.name)
                    .unwrap_or_else(|| "pending".into());
                shared.stats.log_periodic(
                    &enc,
                    shared.is_connected(),
                    shared.viewers.load(Ordering::SeqCst),
                    shared.fps.load(Ordering::SeqCst),
                    shared.bitrate_kbs.load(Ordering::SeqCst),
                    shared.fec_percentage.load(Ordering::SeqCst),
                );
            }
        });
    }

    // 采集 + 编码主循环（带重建：显示器/编码器异常恢复）
    let _rt = rt;
    // 显示器防休眠 RAII 守卫（绑定采集主线程：按 viewer 0 <-> >0 切换
    // ES_DISPLAY_REQUIRED | ES_SYSTEM_REQUIRED，进程退出/析构自动恢复
    // ES_CONTINUOUS，无 viewer 时允许机器正常熄屏休眠）。
    let mut keepalive = keepalive::DisplayKeepalive::new();
    // 重建退避 100ms 起步：正常桌面/分辨率切换零退避立即重建；错误路径若
    // 曾稳定运行 ≥5s 则复位退避，彻底消除多次 UAC 切换后永久卡在 3s 的问题。
    let mut backoff = Duration::from_millis(100);
    let mut cached_encoder: Option<String> = cfg.encoder.clone();
    loop {
        let started = Instant::now();
        match run_pipeline(&shared, &cfg, &mut keepalive, &mut cached_encoder) {
            Ok(PipelineExit::DisplayChanged) => {
                backoff = Duration::from_millis(100);
                tracing::info!("pipeline restarting immediately after display change");
                continue;
            }
            Err(e) => {
                // 管线重启间隙同步一次 viewer 数：若所有 viewer 已离开则立即释放保活。
                keepalive.sync(shared.viewers.load(Ordering::SeqCst));
                if started.elapsed() >= Duration::from_secs(5) {
                    backoff = Duration::from_millis(100);
                }
                tracing::warn!(?e, retry_in_ms = backoff.as_millis() as u64, "pipeline restart");
                std::thread::sleep(backoff);
                backoff = (backoff * 2).min(Duration::from_secs(3));
            }
        }
    }
}

enum PipelineExit {
    /// 正常的显示器分辨率/拓扑变更：零退避立即重建。
    DisplayChanged,
}

/// 一轮完整采集→编码管线；返回 DisplayChanged 时零退避重启，返回 Err 时带退避重启。
fn run_pipeline(
    shared: &Arc<Shared>,
    cfg: &RunConfig,
    keepalive: &mut keepalive::DisplayKeepalive,
    cached_encoder: &mut Option<String>,
) -> Result<PipelineExit> {
    // 若进入管线时已有活跃 viewer（如重连/分辨率切换后重建），在枚举显示器
    // 前先启用保活并唤醒可能已熄灭的物理屏；无 viewer 时保持释放态。
    keepalive.sync(shared.viewers.load(Ordering::SeqCst));
    let mut capturer =
        ScreenCapturer::new(cfg.display, cfg.cursor).context("create capturer")?;
    let (w, h) = (capturer.width, capturer.height);
    if capturer.is_gdi() {
        tracing::warn!("running on GDI capture (DXGI unavailable)");
    }

    let fps0 = shared.fps.load(Ordering::SeqCst);
    let bitrate = shared.bitrate_kbs.load(Ordering::SeqCst);
    // 等比降采样（宽 > max_w）：IDR 体积随面积收缩，浏览器首帧不再被
    // 原生 2K/4K 突发冲垮。max_w=0 = 原生。
    let (ew, eh) = if cfg.max_w > 0 && w > cfg.max_w {
        let eh = (((h as u64 * cfg.max_w as u64) / w as u64) as usize).max(2) & !1usize; // 偶数
        (cfg.max_w, eh)
    } else {
        (w, h)
    };
    if (ew, eh) != (w, h) {
        tracing::info!(from = format!("{w}x{h}"), to = format!("{ew}x{eh}"), "downscale enabled");
    }
    // 输入注入坐标换算基准：web 端在编码空间，桌面在原生空间；原点用于
    // 副屏（SetCursorPos 为虚拟屏绝对坐标）
    input::set_viewport((w, h), (ew, eh), capturer.origin);
    let mut scale_buf: Vec<u8> = Vec::new();
    let mut enc = match cached_encoder.as_deref() {
        Some(name) => match VideoEncoder::with_name(name, ew, eh, fps0, bitrate) {
            Ok(e) => e,
            Err(e) if cfg.encoder.is_none() => {
                tracing::warn!(?e, encoder = name, "cached encoder unavailable, re-probing");
                let fresh = VideoEncoder::new(ew, eh, fps0, bitrate)?;
                *cached_encoder = Some(fresh.name.clone());
                fresh
            }
            Err(e) => return Err(e),
        },
        None => {
            let fresh = VideoEncoder::new(ew, eh, fps0, bitrate)?;
            *cached_encoder = Some(fresh.name.clone());
            fresh
        }
    };
    shared.set_encoder_meta(EncoderMeta {
        name: enc.name.clone(),
        hw: enc.hw,
        width: ew,
        height: eh,
    });
    // config 在 transport 连接时/已连接时都会发送；已连接则补发一次
    shared.ctrl_send(ControlMsg(serde_json::json!({
        "type": "config", "codec": "h264", "width": ew, "height": eh,
        "fps": fps0, "fecPercentage": shared.fec_percentage.load(Ordering::SeqCst),
        "shardPayload": framing::SHARD_PAYLOAD_TARGET,
        "encoder": enc.name, "encoderHw": enc.hw,
        "startedUnixMs": now_ms(),
    })));

    let mut frame_index: u32 = 0; // 帧号从 0 单调递增（起始值取 MAX 会在 wrap 后令按序定稿的接收端永久失效）
    let mut next_tick = Instant::now();
    let mut prev_viewers: usize = 0;
    let mut prev_cap: u64 = 0;
    let mut prev_skip: u64 = 0;
    let mut prev_cur_only: u64 = 0;
    loop {
        // ---- frame pacing（fps 可被 QoS/setParams 动态调整）----
        let fps = shared.fps.load(Ordering::SeqCst).max(1);
        let interval = Duration::from_secs_f64(1.0 / fps as f64);
        let now = Instant::now();
        if next_tick > now {
            std::thread::sleep(next_tick - now);
        }
        next_tick += interval;
        if next_tick <= now {
            next_tick = now + interval; // 掉队重锚定（Sunshine/Linux handle_pacing 同款）
        }

        // ---- viewer 增加时强制产帧（静止桌面下新 viewer 否则等不到 IDR）----
        let viewers = shared.viewers.load(Ordering::SeqCst);
        // 仅在有活跃 viewer 时阻止物理显示器熄屏/系统休眠；归零后立即释放。
        keepalive.sync(viewers);
        if viewers > prev_viewers && viewers > 0 {
            tracing::info!(prev = prev_viewers, now = viewers, "viewer joined, force frame");
            capturer.force_frame();
        }
        if viewers == 0 && prev_viewers > 0 {
            // 最后一个 viewer 离开：无人注入，松开残留按键（连接仍在的
            // 场景 Shared::disconnect 不会触发）
            input::release_all_keys();
        }
        prev_viewers = viewers;

        // ---- 剪贴板轮询（内部限频 200ms；连接断开时 ctrl_send 自行丢弃）----
        clipboard::poll(&shared);

        // ---- 采集 ----
        let t_cap = Instant::now();
        match capturer.next(Duration::from_millis(1))? {
            CaptureOutcome::DesktopSwitch => {
                // 立即通知输入注入线程重锚桌面，避免 UAC/登录切换后键鼠滞后
                input::rebind_desktop();
                match capturer.rebind_input_desktop() {
                    Ok(true) => {
                        input::set_viewport((w, h), (ew, eh), capturer.origin);
                        if let Err(e) = enc.force_idr() {
                            tracing::warn!(?e, "force_idr on desktop switch failed");
                        }
                        tracing::info!("in-place desktop switch completed without pipeline restart");
                    }
                    Ok(false) => return Ok(PipelineExit::DisplayChanged),
                    Err(e) => {
                        tracing::warn!(?e, "in-place desktop rebind failed, restarting pipeline");
                        return Err(e.into());
                    }
                }
            }
            CaptureOutcome::Reinit => return Ok(PipelineExit::DisplayChanged),
            CaptureOutcome::NoChange => {}
            CaptureOutcome::Frame(bgra) => {
                // 未连接不编码（省 CPU；rustdesk 无订阅者时不采）
                if shared.is_connected() && shared.viewers.load(Ordering::SeqCst) > 0 {
                    let cap_ms = t_cap.elapsed().as_secs_f64() * 1000.0;
                    shared.stats.capture_time(cap_ms);

                    // ---- 按需 IDR（viewer frameLoss / 显式请求）----
                    if shared.idr_requested.swap(false, Ordering::SeqCst) {
                        if let Err(e) = enc.force_idr() {
                            tracing::warn!(?e, "force_idr failed");
                        } else {
                            shared.stats.idr_forced();
                        }
                    }
                    // 码率热调
                    enc.set_bitrate(shared.bitrate_kbs.load(Ordering::SeqCst));

                    // ---- 编码 ----
                    let t_enc = Instant::now();
                    let frame_in: &[u8] = if (ew, eh) != (w, h) {
                        // composited 是 DXGI 原生 pitch 的行距缓冲（可能 > w*4，
                        // 假设紧凑行距会造成行错位——生产实测）。以 len/h 取真实
                        // 行距喂 ARGBScale。
                        let pitch = bgra.len() / h.max(1);
                        scrap::scale_bgra(bgra, pitch, w, h, ew, eh, &mut scale_buf);
                        &scale_buf
                    } else {
                        bgra
                    };
                    let packets = enc
                        .encode_bgra(frame_in, frame_index as i64)
                        .with_context(|| format!("encode frame {frame_index}"))?;
                    let enc_ms = t_enc.elapsed().as_secs_f64() * 1000.0;
                    shared.stats.encode_time(enc_ms);
                    if packets.iter().any(|p| p.key) {
                        tracing::debug!(frame = frame_index, "keyframe emitted");
                    }
                    // 单帧可能产出多个包（编码器内部缓存/重排，理论上 CBR 无 B 帧为 1 个）
                    for (i, p) in packets.iter().enumerate() {
                        let pkt_frame = frame_index.wrapping_add(i as u32);
                        let fec = shared.fec_percentage.load(Ordering::SeqCst);
                        let capture_us = Shared::unix_us();
                        let media = framing::build_packets(
                            &p.data, pkt_frame, framing::CODEC_H264, p.key, capture_us, fec,
                        );
                        let bytes: u64 = media.iter().map(|x| x.len() as u64).sum();
                        let shard_count = media.len();
                        shared.stats.frame_sent(p.key, bytes);
                        shared.media_send(media);
                        shared.ctrl_send(ControlMsg(serde_json::json!({
                            "type": "frameStats",
                            "frameIndex": pkt_frame,
                            "captureMs": (cap_ms * 100.0).round() / 100.0,
                            "encodeMs": (enc_ms * 100.0).round() / 100.0,
                            "bytes": bytes,
                            "keyframe": p.key,
                            "shards": shard_count,
                            "sentUnixUs": Shared::unix_us(),
                        })));
                    }
                    frame_index = frame_index.wrapping_add(packets.len() as u32);
                }
            }
        }
        // 在 match 结束后释放 capturer 的可变借用再读取累计计数增量。
        let d_cap = capturer.frames_captured.saturating_sub(prev_cap);
        let d_skip = capturer.frames_skipped_equal.saturating_sub(prev_skip);
        let d_cur = capturer.cursor_only_frames.saturating_sub(prev_cur_only);
        if d_cap > 0 {
            shared.stats.frames_captured.fetch_add(d_cap, Ordering::Relaxed);
            prev_cap = capturer.frames_captured;
        }
        if d_skip > 0 {
            shared.stats.frames_skipped_equal.fetch_add(d_skip, Ordering::Relaxed);
            prev_skip = capturer.frames_skipped_equal;
        }
        if d_cur > 0 {
            shared.stats.cursor_only_frames.fetch_add(d_cur, Ordering::Relaxed);
            prev_cur_only = capturer.cursor_only_frames;
        }
    }
}

fn now_ms() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap_or_default()
        .as_millis() as u64
}

fn init_tracing(log_file: Option<&str>) -> Result<()> {
    use tracing_subscriber::EnvFilter;
    let filter =
        EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("info,mvp=debug"));
    let builder = tracing_subscriber::fmt()
        .with_env_filter(filter)
        .with_target(true)
        .with_thread_names(false)
        .with_ansi(false);
    match log_file {
        Some(path) => {
            // 服务形态：追加写 --log-file（父目录按需创建；路径由 core 经
            // 规范 §3 解析）。写侧带大小轮转（rotating_file，规范 §3.2：
            // 8MB×3 份）——host 的 1s stats 行是日志量大头，仅靠外部治理
            // 不可持续。
            if let Some(parent) = std::path::Path::new(path).parent() {
                std::fs::create_dir_all(parent).ok();
            }
            let rf = RotatingFile::open(path, LOG_ROTATE_MAX_BYTES, LOG_ROTATE_KEEP)
                .with_context(|| format!("open log file {path}"))?;
            let mk = MakeRotating(std::sync::Mutex::new(rf));
            builder.with_writer(mk).init();
        }
        None => builder.init(),
    }
    Ok(())
}

/// 单文件轮转上限与保留份数（规范 §3.2；测试经 RotatingFile::open 参数
/// 注入小值驱动边界）。
const LOG_ROTATE_MAX_BYTES: u64 = 8 << 20;
const LOG_ROTATE_KEEP: u32 = 3;

/// 大小轮转的追加写文件：超过 max 时 rename 链（.1 最新、keep 最旧被
/// 覆盖）后重开；轮转/重开失败静默继续向旧句柄追加——轮转问题绝不
/// 阻断日志本身。
struct RotatingFile {
    path: std::path::PathBuf,
    f: std::fs::File,
    size: u64,
    max: u64,
    keep: u32,
}

impl RotatingFile {
    fn open(path: &str, max: u64, keep: u32) -> std::io::Result<Self> {
        let f = std::fs::OpenOptions::new().create(true).append(true).open(path)?;
        let size = f.metadata().map(|m| m.len()).unwrap_or(0);
        Ok(Self { path: path.into(), f, size, max, keep })
    }

    fn rotate(&mut self) {
        let _ = std::io::Write::flush(&mut self.f);
        for i in (1..self.keep).rev() {
            let _ = std::fs::rename(
                format!("{}.{}", self.path.display(), i),
                format!("{}.{}", self.path.display(), i + 1),
            );
        }
        if std::fs::rename(&self.path, format!("{}.1", self.path.display())).is_ok() {
            if let Ok(nf) = std::fs::OpenOptions::new().create(true).append(true).open(&self.path)
            {
                self.f = nf;
                self.size = 0;
            }
        }
        // 失败路径：保持旧句柄继续追加（体积失控但日志不丢）。
    }
}

impl std::io::Write for RotatingFile {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        // 超限先轮转再落盘：当前记录进新文件，旧内容完整归档。
        if self.size + buf.len() as u64 > self.max {
            self.rotate();
        }
        let n = std::io::Write::write(&mut self.f, buf)?;
        self.size += n as u64;
        Ok(n)
    }
    fn flush(&mut self) -> std::io::Result<()> {
        std::io::Write::flush(&mut self.f)
    }
}

/// tracing MakeWriter 适配：fmt 子系统按行调用 make_writer；std 未给
/// MutexGuard 提供 io::Write 转发，包一层显式委托，轮转状态在锁内串行更新。
struct MakeRotating(std::sync::Mutex<RotatingFile>);

struct RotatingGuard<'a>(std::sync::MutexGuard<'a, RotatingFile>);

impl std::io::Write for RotatingGuard<'_> {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        self.0.write(buf)
    }
    fn flush(&mut self) -> std::io::Result<()> {
        self.0.flush()
    }
}

impl<'a> tracing_subscriber::fmt::MakeWriter<'a> for MakeRotating {
    type Writer = RotatingGuard<'a>;
    fn make_writer(&'a self) -> Self::Writer {
        RotatingGuard(self.0.lock().expect("log writer mutex"))
    }
}

#[cfg(test)]
mod main_tests {
    use super::*;
    use std::io::Write as _;

    /// 轮转语义（规范 §3.2）：超限先轮转再落盘（当前记录进新文件）；
    /// keep 封顶（.4 不出现、.3 存在）。max 注入小值驱动边界。
    #[test]
    fn rotating_file_rotation() {
        let dir = std::env::temp_dir().join(format!("xnc-logrot-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("xnc-host.log");
        let _ = std::fs::remove_file(&path);
        for i in 1..=5 {
            let _ = std::fs::remove_file(dir.join(format!("xnc-host.log.{i}")));
        }
        let ps = path.to_str().unwrap().to_string();

        let mut w = RotatingFile::open(&ps, 10, LOG_ROTATE_KEEP).unwrap();
        w.write_all(b"0123456789A").unwrap(); // 11B > 10B → 轮转（旧空）后写入
        w.write_all(b"BCDEFGHIJKL").unwrap(); // 再超限 → 首段进 .1
        assert_eq!(std::fs::read(dir.join("xnc-host.log.1")).unwrap(), b"0123456789A");
        assert_eq!(std::fs::read(&path).unwrap(), b"BCDEFGHIJKL");

        for _ in 0..5 {
            w.write_all(b"0123456789Z").unwrap();
        }
        assert!(!dir.join("xnc-host.log.4").exists(), "keep cap");
        assert!(dir.join("xnc-host.log.3").exists(), "oldest kept");
        let _ = std::fs::remove_dir_all(&dir);
    }
}
