#!/usr/bin/env python3
"""setup_relay_caddy.py — relay 主机装配 caddy（TCP443 反代 → relay HTTP 腿）。

用法: py -3 deploy/setup_relay_caddy.py <domain> [--env-prefix RELAY1_] [--acme-mode http|alidns]
流程: 确认 caddy → 写 Caddyfile（域名反代 127.0.0.1:8080；alidns 模式走 DNS-01）→
重启 caddy → 等待 ACME 签发 → 验证 https://<domain>/healthz。
"""
import argparse
import pathlib
import sys
import time

import paramiko

HERE = pathlib.Path(__file__).resolve().parent


def load_env(prefix):
    env = {}
    for line in (HERE / ".env").read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if line and not line.startswith("#") and "=" in line:
            k, v = line.split("=", 1)
            if k.startswith(prefix):
                env[k[len(prefix):].lower()] = v
    return env


def load_top_env(keys):
    wanted = set(keys)
    env = {}
    for line in (HERE / ".env").read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if line and not line.startswith("#") and "=" in line:
            k, v = line.split("=", 1)
            if k in wanted:
                env[k] = v.strip()
    return env


CADDYFILE = """{{
    # UDP443 归 relay 的 WT 腿——禁 h3（caddy 只绑 TCP，避免冲突）；
    # 禁 h2：浏览器 RFC 8441 extended CONNECT WS 转发兼容性问题，统一 h1。
    servers {{
        protocols h1
    }}
}}

{domain} {{
    reverse_proxy 127.0.0.1:8080
}}
"""

CADDYFILE_ALIDNS = """{{
    # UDP443 归 relay 的 WT 腿——禁 h3；禁 h2 规避 RFC 8441 WS 转发问题。
    servers {{
        protocols h1
    }}
}}

{domain} {{
    tls {{
        dns alidns {{
            access_key_id {{env.ALIDNS_ACCESS_KEY_ID}}
            access_key_secret {{env.ALIDNS_ACCESS_KEY_SECRET}}
        }}
    }}
    reverse_proxy 127.0.0.1:8080
}}
"""


def run(cli, cmd, timeout=120):
    _, o, e = cli.exec_command(cmd, timeout=timeout)
    out = o.read().decode(errors="replace").strip()
    err = e.read().decode(errors="replace").strip()
    return out, err


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("domain")
    ap.add_argument("--env-prefix", default="RELAY1_")
    ap.add_argument("--acme-mode", choices=["http", "alidns"], default="http",
                    help="ACME 挑战方式：http（默认 80/443）或 alidns（DNS-01，需含 caddy-dns/alidns 插件的 caddy 二进制）")
    args = ap.parse_args()

    env = load_env(args.env_prefix)
    if not env.get("ssh_host"):
        sys.exit(f"missing {args.env_prefix}SSH_HOST")

    alidns_env = {}
    if args.acme_mode == "alidns":
        alidns_env = load_top_env(["ALIDNS_ACCESS_KEY_ID", "ALIDNS_ACCESS_KEY_SECRET"])
        missing = [k for k in ("ALIDNS_ACCESS_KEY_ID", "ALIDNS_ACCESS_KEY_SECRET") if not alidns_env.get(k)]
        if missing:
            sys.exit(f"deploy/.env missing {', '.join(missing)} required for --acme-mode alidns")

    cli = paramiko.SSHClient()
    cli.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    user = env.get("ssh_user", "root")
    cli.connect(env["ssh_host"], port=int(env.get("ssh_port", "22")),
                username=user,
                password=env.get("ssh_password", ""),
                look_for_keys=False, allow_agent=False)
    print(f"[caddy] connected: {user}@{env['ssh_host']}")

    ver, _ = run(cli, "caddy version 2>/dev/null || echo MISSING")
    if ver == "MISSING":
        print("[caddy] installing from ubuntu repo...")
        out, err = run(cli, "DEBIAN_FRONTEND=noninteractive apt-get install -y caddy 2>&1 | tail -2", timeout=300)
        if out:
            print(f"[caddy] {out}")
        if err:
            print(f"[caddy:stderr] {err}")
        ver, _ = run(cli, "caddy version 2>/dev/null || echo MISSING")
        if ver == "MISSING":
            sys.exit("caddy install failed")
    print(f"[caddy] version: {ver}")

    if args.acme_mode == "alidns":
        has_mod, _ = run(cli, "caddy list-modules 2>/dev/null | grep -q 'dns.providers.alidns' && echo YES || echo NO")
        if has_mod != "YES":
            cli.close()
            sys.exit(
                "installed caddy binary lacks dns.providers.alidns module; "
                "install a custom build with github.com/caddy-dns/alidns before using --acme-mode alidns"
            )

    sftp = cli.open_sftp()
    if args.acme_mode == "alidns":
        env_body = (
            f"ALIDNS_ACCESS_KEY_ID={alidns_env['ALIDNS_ACCESS_KEY_ID']}\n"
            f"ALIDNS_ACCESS_KEY_SECRET={alidns_env['ALIDNS_ACCESS_KEY_SECRET']}\n"
        )
        with sftp.open("/etc/caddy/alidns.env", "w") as f:
            f.write(env_body)
        sftp.chmod("/etc/caddy/alidns.env", 0o600)
        run(cli, "chown root:caddy /etc/caddy/alidns.env 2>/dev/null || chown root:root /etc/caddy/alidns.env")
        run(cli, "mkdir -p /etc/systemd/system/caddy.service.d")
        dropin = "[Service]\nEnvironmentFile=/etc/caddy/alidns.env\n"
        with sftp.open("/etc/systemd/system/caddy.service.d/alidns.conf", "w") as f:
            f.write(dropin)
        template = CADDYFILE_ALIDNS
    else:
        template = CADDYFILE

    with sftp.open("/etc/caddy/Caddyfile", "w") as f:
        f.write(template.format(domain=args.domain))
    sftp.close()
    print(f"[caddy] Caddyfile written ({args.domain} -> 127.0.0.1:8080, acme={args.acme_mode})")

    if args.acme_mode == "alidns":
        out, err = run(cli, "systemctl daemon-reload && systemctl restart caddy && systemctl is-active caddy")
    else:
        out, err = run(cli, "systemctl restart caddy && systemctl is-active caddy")
    print(f"[caddy] service: {out or err}")

    # ACME 签发 + 就绪探测（最长 60s）。
    for i in range(12):
        time.sleep(5)
        code, _ = run(cli, f"curl -s --max-time 5 -o /dev/null -w '%{{http_code}}' https://{args.domain}/healthz")
        print(f"[caddy] https probe try {i+1}: {code}")
        if code == "200":
            print("[caddy] OK — TLS term + proxy verified")
            cli.close()
            return
    _, journal = run(cli, "journalctl -u caddy -n 15 --no-pager")
    print(journal)
    cli.close()
    sys.exit(1)


if __name__ == "__main__":
    main()
