#!/usr/bin/env python3
"""Direct WinUSB/libusb Fastboot flasher for USRDATA-only flashing on Windows.

Bypasses fastboot.exe hanging on '< waiting for any device >' when Zadig binds
0E8D:201C to generic WinUSB instead of the Android Bootloader Interface GUID.

Usage:
    python tools/fastboot_flash_usrdata.py <userdata_universal.ubi> --libusb-dir <dir_containing_libusb-1.0.dll> [--no-reboot]
"""
import argparse
import os
from pathlib import Path
import time
import usb.backend.libusb1
import usb.core
import usb.util


def open_fastboot(libusb_dir: str | None = None):
    backend = None
    if libusb_dir:
        os.add_dll_directory(libusb_dir)
        backend = usb.backend.libusb1.get_backend(
            find_library=lambda _: os.path.join(libusb_dir, "libusb-1.0.dll")
        )
    dev = usb.core.find(idVendor=0x0E8D, idProduct=0x201C, backend=backend)
    if dev is None:
        raise RuntimeError("Fastboot device 0E8D:201C not found via libusb")
    cfg = dev.get_active_configuration()
    intf = cfg[(0, 0)]
    ep_out = usb.util.find_descriptor(
        intf,
        custom_match=lambda e: usb.util.endpoint_direction(e.bEndpointAddress) == usb.util.ENDPOINT_OUT,
    )
    ep_in = usb.util.find_descriptor(
        intf,
        custom_match=lambda e: usb.util.endpoint_direction(e.bEndpointAddress) == usb.util.ENDPOINT_IN,
    )
    assert ep_out is not None and ep_in is not None
    return dev, ep_out, ep_in


def fb_cmd(ep_out, ep_in, cmd: str, timeout_ms: int = 30000):
    print(f">>> {cmd}", flush=True)
    ep_out.write(cmd.encode("ascii"), timeout=timeout_ms)
    while True:
        resp = bytes(ep_in.read(256, timeout=timeout_ms))
        tag = resp[:4].decode("ascii", "replace")
        msg = resp[4:].decode("ascii", "replace")
        if tag == "INFO":
            print(f"    INFO: {msg}", flush=True)
        else:
            print(f"    {tag}: {msg}", flush=True)
            return tag, msg


def fb_flash_partition(ep_out, ep_in, part: str, img_path: Path):
    data = img_path.read_bytes()
    print(f"Image: {img_path} ({len(data)} bytes)", flush=True)
    tag, msg = fb_cmd(ep_out, ep_in, f"erase:{part}", timeout_ms=60000)
    if tag != "OKAY":
        raise RuntimeError(f"erase:{part} failed: {tag} {msg}")
    tag, msg = fb_cmd(ep_out, ep_in, f"download:{len(data):08x}", timeout_ms=30000)
    if tag != "DATA":
        raise RuntimeError(f"download failed: {tag} {msg}")
    expected = int(msg, 16)
    assert expected == len(data), f"expected {expected} != {len(data)}"
    chunk = 16384
    t0 = time.time()
    for i in range(0, len(data), chunk):
        ep_out.write(data[i : i + chunk], timeout=30000)
    print(f"    Sent {len(data)} bytes in {time.time() - t0:.2f}s", flush=True)
    while True:
        resp = bytes(ep_in.read(256, timeout=60000))
        tag = resp[:4].decode("ascii", "replace")
        msg = resp[4:].decode("ascii", "replace")
        if tag == "INFO":
            print(f"    INFO: {msg}", flush=True)
        else:
            print(f"    {tag}: {msg}", flush=True)
            if tag != "OKAY":
                raise RuntimeError(f"download finalize failed: {tag} {msg}")
            break
    tag, msg = fb_cmd(ep_out, ep_in, f"flash:{part}", timeout_ms=120000)
    if tag != "OKAY":
        raise RuntimeError(f"flash:{part} failed: {tag} {msg}")


def main():
    ap = argparse.ArgumentParser(description="Safe USRDATA-only Fastboot flasher via libusb")
    ap.add_argument("image", help="Path to userdata_universal.ubi")
    ap.add_argument("--libusb-dir", default=None, help="Directory containing libusb-1.0.dll (Windows)")
    ap.add_argument("--no-reboot", action="store_true")
    args = ap.parse_args()

    img_path = Path(args.image)
    assert img_path.is_file(), f"Missing image: {img_path}"
    _, ep_out, ep_in = open_fastboot(args.libusb_dir)
    fb_flash_partition(ep_out, ep_in, "USRDATA", img_path)
    if not args.no_reboot:
        tag, msg = fb_cmd(ep_out, ep_in, "reboot", timeout_ms=15000)
        print(f"REBOOT -> {tag}: {msg}", flush=True)


if __name__ == "__main__":
    main()
