# 刷机提权与 2019 Slot B 纯 `/data` 自启指南

## 1. 硬件差异与防变砖红线

叮咚 mini2 存在不同 NAND 与固件签名批次，刷机前**务必先做 128 MiB 全片只读备份**：

| 项目 | 2018 出厂批次 | 2019 OTA / Samsung 批次（本项目实测） |
| :--- | :--- | :--- |
| NAND | Toshiba 256 MB 等 | **Samsung `EC F1 00 95 42 C6` (128 MiB SLC)** |
| 内存 | 128 MB DDR3L | 128 MB DDR3L (`MemTotal: 113280 kB`) |
| 活跃系统槽位 | Slot A (`mtd8`) | **Slot B (`ROOTFS2`, `mtd9`)** |
| `/usr/bin/android-gadget-setup` | 软链到 `/data/usr/bin/` | **真实文件**（导致 `custom-boot.sh` 不会自动执行） |
| `UBOOT` RSA-2048 公钥 | 2018 密钥 | **与 2018 不同！切勿跨版本刷写签名分区** |

> **安全铁律**：永远不要覆盖 `pgpt`、`UBOOT`、`NVRAM`、`BOOTIMG1/2`、`SEC_RO`、`TEE1/2`、`ROOTFS1/2`、`MISC`、`BMT_RSV`。  
> 本方案只修改未签名的 **`USRDATA` (`mtd10`)**。

## 2. Windows 下刷入 `USRDATA` 的两个常见坑与配套脚本

1. **BROM 串口抢占问题**：Windows 已装 MTK `usbser` 驱动时，`libusb` 容易错过 BROM 握手窗口。  
   使用 `tools/lock_brom_com.py` 每 20ms 轮询 COM 口锁定看门狗后，再用 Zadig 将 `0E8D:0003` 替换为 `WinUSB`。
2. **`fastboot.exe` 卡 `< waiting for any device >`**：Zadig 绑定的通用 WinUSB GUID 与 Google Android Bootloader Interface GUID 不一致。  
   使用 `tools/fastboot_flash_usrdata.py` 直接走 `pyusb`/`libusb` 协议，仅擦写并刷入 `USRDATA` (`mtd10`)。

## 3. 2019 Slot B 实现 100% 纯 `/data` 冷启动自启的 4 个关键点

因为 2019 Slot B 的 `/usr/bin/android-gadget-setup` 不是软链，标准 `custom-boot.sh` 不会自动运行。我们实测出一条**完全不改 `ROOTFS2`、100% 稳定**的冷启动链路：

1. **修复 `6627_btservice.service` 启动段错误**：  
   由于 `appmainprog.service` 与 `dingdong.service` 都 `Requires=6627_btservice.service`，缺失 `/data/misc/bluedroid/bt_stack.conf` 会导致 `btservice` SIGSEGV 并每 90 秒级联杀掉 `appmainprog` 和 `dingdong`。  
   ```sh
   mkdir -p /data/misc/bluedroid /data/misc/bluetooth
   touch /data/misc/bluedroid/bt_stack.conf
   ```
2. **写入 `WifiConfig`（必须是 JSON 字符串！）**：  
   Stock `/usr/bin/dingdong` 从 `/data/dingdong/etc/appconfig.json` 读取 `WifiConfig` 字段，且其值必须是**转义后的 JSON 字符串**（见 `configs/appconfig.example.json`），否则启动时会尝试连硬编码的测试热点 `ll-yx-demo` 并卡在离线状态。
3. **保留 `/data/dingdong/etc/log.txt`**：  
   保证 `daemon.bin` 开机拉起 `android-tools-adbd.service`，随时保留 `root` ADB 救砖通道。
4. **挂接官方钩子 `/data/custom-exe-pro` + cgroup 逃逸**：  
   Wi-Fi 连通后，`dingdong` 的 `OfficialPortal::OnNetFirstConnected` 会自动执行 `/data/custom-exe-pro <SN>`。  
   由于 2019 BusyBox 没有 `setsid`，请使用 `nohup` 启动 `start-ha-assist.sh`；并在 `start-ha-assist.sh` 开头将自身 PID 移出 `dingdong.service` 的 cgroup：
   ```sh
   echo $$ > /sys/fs/cgroup/systemd/cgroup.procs 2>/dev/null || true
   echo $$ > /sys/fs/cgroup/cpu,cpuacct/cgroup.procs 2>/dev/null || true
   ```
   随后再执行 `systemctl stop --no-block dingdong.service appmainprog.service 6627_btservice.service ...`，即可安全释放全部冗余服务而不误杀 `ha-assist`！

## 4. 硬件接口速查（2019 `LS-TOP2` 实测）

- **播放 `/dev/snd/pcmC0D0p`**：2ch `S16_LE`，**`48000 Hz`**（`24000 Hz` 会报 `EINVAL`，程序已自动重采样）。需先 `echo 1 > /sys/class/accdet/accdet/switch_attrs/switch_control` 并配置 `amixer`（已内置在 `initAudioPath()`）。
- **录音 `/dev/snd/pcmC0D1c`**：8ch **`S32_LE` `16000 Hz`**，需开启 `Channel Switch=1` 和 `Channel1..4 enable=1`。实测 `ch0..ch3` 为有效麦克风，`ch4=0`，`ch5..ch7` 镜像 `ch1..ch3`。
- **灯环**：`/dev/leds_control`（BGR 字节序）+ `/sys/bus/i2c/devices/1-003f/leds_en`。
- **按键 (`/dev/input/event0..1`)**：`115`=Vol+，`113/114`=Vol-，`237`=O 键（唤醒/打断），`248`=Mic 键（唤醒/打断），`249`=Moon 键（停止）。
