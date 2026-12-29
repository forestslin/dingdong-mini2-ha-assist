# 叮咚 mini2 (`MT8516`) × Home Assistant 私人语音助理

> 将闲置的 **叮咚 mini2 (`LS-TOP2`, MT8516, 128 MB RAM)** 改造为 **独立插电、免电脑开机自启、本地唤醒、超低延迟** 的 Home Assistant 私人语音助理。  
> 特别完整支持 **2019 OTA Slot B / Samsung `EC F1 00 95 42 C6` 128 MiB NAND** 机型 —— **零修改任何签名系统分区（100% 纯 `/data` 实现）**，彻底避开刷 2018 Slot A 导致的蓝白灯无限重启变砖风险。

*English summary: A lightweight pure-Go (`~7 MB` static `linux/arm64` binary, `~75–81 MB` free RAM on 128 MB DDR3L) always-on voice assistant daemon for DingDong mini2 speakers, integrating Home Assistant (`assist_pipeline/run` WebSocket + `conversation/process` + live dashboard entities + event/HTTP control) with local MFCC+DTW wake word, voice barge-in, continuous multi-turn chat, and optional Alibaba Bailian Qwen 3.1 ASR/TTS (with automatic local Whisper/Piper fallback).*

---

## 核心特性

- **100% 纯 `/data` 冷启动自启（零改动签名分区）**：兼容 2019 Slot B / Samsung 128 MiB 机型，拔掉电脑插任意墙充即自动连 Wi-Fi、从 HA 校时、释放厂商冗余服务、开启 96 MiB ZRAM、启动 Dropbear SSH 和 `ha-assist`。
- **极省内存纯 Go 静态二进制**：编译后仅 ~7 MB，运行后音箱可用内存仍有 **75~81 MiB**（另加 96 MiB ZRAM Swap），无需 Python / PulseAudio / PipeWire。
- **本地唤醒词 + 语音打断 + 连续对话**：
  - 4 麦均值拾音 + 本地 MFCC+DTW 唤醒词（可自定义录制，如「智能管家」），录制与检测切帧逻辑严格一致；
  - **包络对齐 Mel 频域谱减回声抑制** + 滑动窗口 DTW，支持播报期间直接喊唤醒词或按顶部 O / 麦键打断；
  - 默认**单轮简洁交互**（播完即回待机，避免误触与空录音），遇到「放音乐二次确认」等确认提问时自动开启一次 5 秒回复窗口；也可在后台设置中随时勾选「开启连续对话」。
- **全栈 Qwen 3.1 语音链路 + 本地兜底**：
  - 识别（STT）：`qwen-audio-3.1-asr-flash`（实测 `0.4~0.6s`，远场中文几乎零错字），失败自动回退 HA 本地 `Whisper`；
  - 理解与全屋控制（LLM）：HA `Extended OpenAI Conversation`（推荐 `qwen3.8-flash`），兼顾全屋家电控制、实时天气预报与日常百科问答；
  - 合成（TTS）：`qwen-audio-3.1-tts-flash`（温柔女声 `longxiaoxia_v3.1`），**按句并发合成 + 首句抢跑播放**（TTFA 从 `4.8s` 降至 `~0.5s`），失败自动回退 HA 本地 `Piper`。
- **多音箱协同 + 房间位置感知（`peer.go`）**：
  - 局域网 UDP `:8091` 自动发现邻居音箱并在后台互挂跳转链接；
  - 共享同一唤醒词时自动执行 **就近唤醒仲裁**（`~160ms` 比较响度，离你更近的那台应答，远离的自动静默防抢答）；
  - 每台配置独立 `device_id`、`room`、`friendly_name`，对话自动携带 `[设备位置：XX]`，说“开灯/温度多少”默认控/查当前房间；
  - 支持专属事件 `<device_id>_cmd` + 全屋广播事件 `dingdong_all_cmd`（后台一键 `全屋广播`）。
- **内置 Roon（Squeezebox / Slimproto）无损音频终端（`slimproto.go`）**：
  - 纯 Go 实现 Slimproto 协议（UDP `:3483` 自动发现 Roon Server + TCP `:3483` 控制），支持 **无损 FLAC（`mewkiz/flac`）/ PCM / MP3** 播放与 Roon App 音量联动；
  - 语音唤醒/播报时自动暂停释放 `pcmC0D0p`，说完回复无缝续播！只需在 Roon 设置中开启 `Enable Squeezebox Support`。
- **内置 Web 管理后台（`http://<SPEAKER_IP>:8090/`）**：
  - 手机/电脑打开浏览器即可查看实时状态、调音量/静音/测试播报/查看日志；
  - **支持网页直接追加/重录家人唤醒词模板**（热重载生效，无需 SSH 或重启）；
  - **本地声纹识别（认出说话人）**：纯 Go 16 维 MFCC（去 `c0` 音量无关）+ ΔMFCC + 自相关基频 F0 + 对角 GMM 声纹模型，与 Qwen ASR **并行运行（0ms 额外延迟）**，支持在后台直接录入/追加/删除/测试认人，并将识别出的姓名注入大模型及上报 `sensor.dingdong_mini2_speaker`；
  - **本地闹钟 / 倒计时 / 语音提醒**：支持单次、每天、工作日闹钟与倒计时（持久化到 `/data/opt/alarms.json` 断电不丢），到点循环播放柔和铃声 + 温柔女声播报，按顶部 O / 麦键、语音或网页按钮即可停铃；联动 `sensor.dingdong_mini2_alarms` 与 `manage_speaker_alarm` 大模型工具。
- **Home Assistant 仪表盘与双向控制**：
  - 自动上报 6 个实时实体：`sensor.dingdong_mini2_state`、`sensor.dingdong_mini2_volume`、`sensor.dingdong_mini2_last_heard`、`sensor.dingdong_mini2_last_reply`、`sensor.dingdong_mini2_speaker`、`sensor.dingdong_mini2_alarms`；
  - 支持免改 `configuration.yaml` 的 HA 事件控制 `dingdong_mini2_cmd`（`speak` / `volume` / `mute` / `wake` / `stop` / `chime` / `alarm_add` / `timer_add` / `alarm_delete` / `alarm_stop`）；
  - 内置局域网 HTTP API & 管理后台（`:8090`），含 `/`、`/status`、`/log`、`/alarms`、`/alarms/add`、`/alarms/delete`、`/alarms/toggle`、`/alarms/stop`、`/templates`、`/enroll`、`/speakers`、`/speakers/enroll`、`/speakers/test`、`/settings`、`/speak`、`/volume`、`/mute`、`/wake`、`/stop`、`/chime`。

---

## 架构总览

```mermaid
flowchart LR
  Mic["4-Mic Array (pcmC0D1c 8ch S32_LE 16kHz)"] --> Wake["Local MFCC + DTW Wake / Barge-in"]
  Wake --> ASR["Qwen 3.1 ASR (fallback: HA Whisper)"]
  ASR --> HA["Home Assistant (qwen3.8-flash + Weather + Smart Home)"]
  HA --> TTS["Parallel Sentence Qwen 3.1 TTS (fallback: HA Piper)"]
  TTS --> Spk["Speaker (pcmC0D0p 2ch S16_LE 48kHz)"]
  HA <--> Bridge["HA Entities + Event dingdong_mini2_cmd + HTTP :8090"]
```

---

## 目录结构

```text
dingdong-mini2-ha-assist/
├── src/                         # 纯 Go 语音端源码 (linux/arm64 静态编译)
│   ├── main.go                  # 主循环、唤醒/打断、连续对话、并行句子 TTS
│   ├── ha.go                    # HA WebSocket/REST、Qwen 3.1 ASR/TTS、Piper 兜底
│   ├── ha_device.go             # HA 仪表盘实体上报、事件监听、HTTP :8090 管理后台 API
│   ├── web_ui.go                # 内置响应式中文 Web 管理后台（闹钟/声纹/唤醒词/设置/日志）
│   ├── alarms.go                # 本地闹钟、重复闹钟、倒计时与语音提醒引擎
│   ├── alarms_test.go           # 闹钟引擎单元测试
│   ├── peer.go                  # 局域网多音箱发现、就近唤醒仲裁与全屋广播
│   ├── slimproto.go             # 纯 Go Roon (Squeezebox/Slimproto) 无损 FLAC/PCM/MP3 终端
│   ├── voiceprint.go            # 纯 Go 本地声纹识别（MFCC+Δ+F0+对角GMM）
│   ├── voiceprint_test.go       # 声纹识别单元测试
│   ├── wake.go                  # MFCC 特征提取、CMN、DTW 模板匹配
│   ├── sw_aec.go                # 包络对齐 + Mel 域谱减回声抑制 + 软件参考 NLMS
│   ├── aec.go                   # 双通道硬件回环 NLMS（供带硬件回环的机型复用）
│   ├── alsa_linux.go            # 纯 Go ALSA ioctl PCM 录音/播放
│   ├── led.go                   # /dev/leds_control 环形灯控制 (BGR)
│   └── keys.go                  # evdev 实体按键监听 (O/Mic/Moon/Vol±)
├── deploy/
│   ├── custom-exe-pro           # 2019 Slot B 官方联网钩子入口
│   ├── start-ha-assist.sh       # cgroup 逃逸、停冗余服务、ZRAM、SSH、Wi-Fi、HA 校时
│   └── deploy_ssh.py            # 免 sftp-server 的 Wi-Fi Dropbear SSH 无线部署脚本
├── configs/
│   ├── ha-assist.example.json   # 配置文件模板
│   ├── appconfig.example.json   # 2019 Slot B WifiConfig JSON 字符串模板
│   ├── HA_DASHBOARD_CARD.yaml   # HA Lovelace 仪表盘卡片 YAML
│   └── extended_openai_prompt.md# 大模型角色 Prompt + 天气工具函数 YAML
├── tools/
│   ├── lock_brom_com.py         # Windows COM 口抢锁 BROM 看门狗辅助脚本
│   └── fastboot_flash_usrdata.py# 直连 WinUSB/libusb 刷写 USRDATA 脚本
├── docs/
│   ├── 01-flashing-and-2019-autostart.md
│   └── 02-home-assistant-setup.md
├── build.ps1                    # Windows 一键编译
└── build.sh                     # Linux/macOS 一键编译
```

---

## 快速开始

### 1. 硬件准备与提权
详见 [docs/01-flashing-and-2019-autostart.md](docs/01-flashing-and-2019-autostart.md)。  
> **重要安全警告**：若你的设备 NAND 为 **Samsung `EC F1 00 95 42 C6` (128 MiB)** 且运行 **2019 Slot B**，**切勿刷写或对齐 `UBOOT`、`BOOTIMG1/2`、`TEE1/2`、`ROOTFS1/2`、`NVRAM`、`SEC_RO`、`MISC`、`pgpt` 或 `BMT_RSV`**，仅刷写 `USRDATA` (`mtd10`) 即可！

### 2. 编译 `ha-assist`

```powershell
# Windows (需要 Go 1.22+)
.\build.ps1
```

```bash
# Linux / macOS
bash build.sh
```

产出文件：`bin/ha-assist`（静态 `linux/arm64` 二进制）。

### 3. 部署到音箱

```bash
# 首次部署（通过 ADB 或 SSH）
scp -O bin/ha-assist root@<SPEAKER_IP>:/data/opt/ha-assist
scp -O deploy/start-ha-assist.sh root@<SPEAKER_IP>:/data/opt/start-ha-assist.sh
scp -O deploy/custom-exe-pro root@<SPEAKER_IP>:/data/custom-exe-pro
scp -O configs/ha-assist.example.json root@<SPEAKER_IP>:/data/opt/ha-assist.json
# 编辑 /data/opt/ha-assist.json 填入你的 HA 地址、Token、百炼 Key 后：
chmod 755 /data/opt/ha-assist /data/opt/start-ha-assist.sh /data/custom-exe-pro
chmod 600 /data/opt/ha-assist.json

# 录制 4 条本地唤醒词模板
/data/opt/ha-assist enroll 4

# 后续无线更新
python deploy/deploy_ssh.py <SPEAKER_IP>
```

### 4. 配置 Home Assistant 与阿里云百炼
详见 [docs/02-home-assistant-setup.md](docs/02-home-assistant-setup.md)。

---

## 实测表现（2019 Samsung 128 MB 真机）

| 指标 | 数值 |
| :--- | :--- |
| 可用内存 | 75 ~ 81 MiB（+ 96 MiB ZRAM） |
| `/data` 占用 | ~4.7 MB / 13 MB（37%） |
| Qwen 3.1 ASR 延迟 | `0.39 ~ 0.60 s` |
| Qwen 3.1 TTS 首句起播 | `~0.5 s`（并行按句合成） |
| 正常唤醒（1.5h） | 0 误唤醒 |
| 冷启动自启 | 独立插墙充自动连网、校时、拉起 SSH 与 `ha-assist` |

---

## 已知硬件差异与鸣谢

- **关于语音打断**：2018 老批次硬件 `hw:0,1` 的 `ch6/ch7` 为扬声器数字回环参考，可做强硬件 AEC；2019 Samsung `LS-TOP2` 实测 `ch0..ch3` 为有效麦、`ch4=0`、`ch5..ch7` 镜像 `ch1..ch3`（无硬件回环）。本项目通过「包络对齐（`envCorr` 可达 `0.99`）+ Mel 频域谱减 + 滑动窗口 DTW」实现无硬件回环条件下的实用语音打断，顶部 **O / 麦键** 则支持任意音量下 50ms 级硬打断。
- **鸣谢**：
  - [duanyudan86/mt8516-speaker-firmware](https://github.com/duanyudan86/mt8516-speaker-firmware) — BROM 只读备份与通用 `USRDATA` 提权工具链
  - [sky007007007/dingdong-mini2-xiaozhi](https://github.com/sky007007007/dingdong-mini2-xiaozhi) — 硬件音频通路、灯环与按键映射参考

## License

[MIT](LICENSE)
