# Home Assistant 与阿里云百炼配置指南

## 1. 阿里云百炼模型授权

在百炼控制台（华北2-北京）进入 **设置 → 业务空间管理 → 选择你的业务空间 → 模型权限流控设置**，打开以下模型的 **「模型调用」** 开关：

- **对话模型（文本）**：`qwen3.8-flash`（注意 `qwen-flash` 将于 `2027-03-01` 下架）
- **语音识别（语音-语音识别）**：`qwen-audio-3.1-asr-flash`
- **语音合成（语音-语音合成）**：`qwen-audio-3.1-tts-flash`

常用 `v3.1` 音色（实测速度与听感）：
- `longxiaoxia_v3.1`（温柔女声，默认）
- `longxiaochun_v3.1`（自然女声）
- `longyue_v3.1`（明快女声）
- `longanhuan_v3.1`（舒缓女声）
- `longshuo_v3.1`（沉稳男声）

> **注意**：`Serena` 不适用于 `qwen-audio-3.1-tts-flash`，会触发 `400 Engine error [411]`。

## 2. Home Assistant 配置

1. **开启 Whisper & Piper 加载项开机自启**（作为本地离线兜底）：  
   **设置 → 加载项 → Whisper / Piper → 打开「开机时启动」与「看门狗」**。
2. **配置 `Extended OpenAI Conversation`**：  
   将模型设为 `qwen3.8-flash`、`max_tokens` 设为 `160`，参考 [configs/extended_openai_prompt.md](../configs/extended_openai_prompt.md) 添加天气信息、角色规范和 `get_weather_forecast` 函数（注意必须使用 `response_variable: _function_result`）。
3. **暴露天气实体给 Assist**：  
   **设置 → 语音助手 → 暴露**，勾选你的 `weather.*` 实体。
4. **添加仪表盘卡片**：  
   复制 [configs/HA_DASHBOARD_CARD.yaml](../configs/HA_DASHBOARD_CARD.yaml) 到 HA 仪表盘。

## 3. 远程控制方式

- **HA 事件控制（无需修改 `configuration.yaml`）**：
  - 事件名：`dingdong_mini2_cmd`
  - 示例数据：
    - `{"action": "speak", "text": "欢迎回家"}`
    - `{"action": "volume", "level": 60}`
    - `{"action": "mute", "on": true}`
    - `{"action": "wake"}` / `{"action": "stop"}` / `{"action": "chime"}`
- **局域网 HTTP API**（端口 `8090`）：
  - `GET /status`：JSON 实时状态（IP、Wi-Fi、音量、音色、可用内存、最后识别/回复、耗时）
  - `GET /log`：查看最近 80 行运行日志
  - `GET /speak?text=...`：立即播报文字
  - `GET /volume?level=60`：设置音量（5~100）
  - `GET /mute?on=1|0`：静音/取消静音（不传则切换）
  - `GET /wake` / `GET /stop` / `GET /chime`

## 4. 唤醒与打断调参说明

`/data/opt/ha-assist.json` 中的关键参数：
- `wake_thresh`：正常待机唤醒 DTW 阈值（默认 `24.8`）。若易误唤醒可调小（如 `22.5`），若远场偏难唤醒可调大（如 `25.5`）。
- `barge_thresh`：播报期语音打断阈值（默认 `25.6`）。结合 `/log` 里的 `barge mel: minRaw=... minSup=...` 微调。
- `mic_db_thresh`：语音起始能量门限（默认 `-44.0` dB）。

## 5. 安全建议

- 首次 SSH 登录后请用 `passwd` 修改默认密码 `dingdong`。
- 建议在路由器后台为音箱 MAC 绑定固定 IP。
- 如需撤销临时 HA 长期访问令牌，请在新建专用令牌后同步更新 `/data/opt/ha-assist.json` 并重启 `ha-assist`。
