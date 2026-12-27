#!/usr/bin/env python3
"""Deploy compiled ha-assist binary to a DingDong mini2 over Dropbear SSH (no sftp-server required).

Usage:
    python deploy/deploy_ssh.py <speaker_ip> [--password dingdong] [--binary bin/ha-assist]
"""
import argparse
from pathlib import Path
import paramiko


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("host", help="Speaker LAN IP address")
    ap.add_argument("--user", default="root")
    ap.add_argument("--password", default="dingdong")
    ap.add_argument("--binary", default="bin/ha-assist")
    args = ap.parse_args()

    bin_path = Path(args.binary)
    if not bin_path.is_file():
        raise SystemExit(f"Binary not found: {bin_path} (run build.ps1 or build.sh first)")

    data = bin_path.read_bytes()
    ssh = paramiko.SSHClient()
    ssh.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    ssh.connect(args.host, username=args.user, password=args.password, timeout=10)

    stdin, out, _ = ssh.exec_command("cat > /data/opt/ha-assist.new && chmod 755 /data/opt/ha-assist.new")
    stdin.write(data)
    stdin.channel.shutdown_write()
    rc = out.channel.recv_exit_status()
    if rc != 0:
        raise SystemExit(f"Upload failed with exit code {rc}")
    print(f"Uploaded {len(data)} bytes -> /data/opt/ha-assist.new")

    cmd = (
        "mv /data/opt/ha-assist.new /data/opt/ha-assist && "
        "killall ha-assist 2>/dev/null || true; sleep 0.5; "
        "nohup /data/opt/ha-assist run >/dev/null 2>&1 </dev/null & "
        "sleep 3; tail -n 8 /data/opt/ha-assist.log"
    )
    _, out, _ = ssh.exec_command(cmd)
    print(out.read().decode("utf-8", errors="replace"))
    ssh.close()


if __name__ == "__main__":
    main()
