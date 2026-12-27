#!/usr/bin/env python3
"""COM-only MT8516 BROM watchdog locker for Windows hosts where usbser grabs 0E8D:0003.

Polls COM ports every 20 ms, performs BROM handshake via mt8516-speaker-firmware's
wait_brom module, disables the watchdog, and keeps the device locked so you can
safely replace 0E8D:0003 with WinUSB in Zadig without missing the boot window.

Usage:
    python tools/lock_brom_com.py --nand-reader-dir <path/to/mt8516-speaker-firmware/tools/nand-reader>
"""
import argparse
import sys
import time


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--nand-reader-dir", required=True, help="Path to mt8516-speaker-firmware/tools/nand-reader")
    ap.add_argument("--timeout", type=int, default=300)
    args = ap.parse_args()

    sys.path.insert(0, args.nand_reader_dir)
    import wait_brom as wb  # type: ignore

    wb.log("COM-only BROM locker ready (waiting for 0E8D:0003 COM port)...")
    deadline = time.monotonic() + args.timeout
    while time.monotonic() < deadline:
        hits = wb.scan_com_ports()
        if hits:
            port_name, vid, pid, desc = hits[0]
            wb.log(f"Captured BROM COM port: {port_name} ({vid:04X}:{pid:04X} - {desc})")
            try:
                info = wb.handshake_com_port(port_name)
                if info and info.get("wdt_disabled"):
                    tc = info.get("target_config") or {}
                    hw = f"0x{info['hwcode']:04x}" if info.get("hwcode") is not None else "unknown"
                    wb.log(
                        f"LOCKED! wdt_disabled=True hwcode={hw} "
                        f"sbc={tc.get('sbc')} sla={tc.get('sla')} daa={tc.get('daa')}"
                    )
                    print(
                        "\n>>> Keep the USB cable plugged in, open Zadig:\n"
                        "    1. Options -> List All Devices\n"
                        "    2. Select MTK USB Port (VID_0E8D&PID_0003)\n"
                        "    3. Choose WinUSB -> Replace Driver\n",
                        flush=True,
                    )
                    return 0
                wb.log(f"Handshake result: {info}, retrying...")
            except Exception as e:
                wb.log(f"COM handshake retry ({port_name}): {e}")
        time.sleep(0.02)
    wb.log(f"Timed out after {args.timeout}s")
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
