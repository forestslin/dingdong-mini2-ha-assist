# 如何适配你自己的 Home Assistant（完整中文说明）

本指南按从零开始的顺序，说明如何把本项目接入**你自己的 Home Assistant**。支持两种玩法：
- **模式 A（推荐）**：阿里云百炼 **Qwen 3.1 ASR + TTS + `qwen3.8-flash`**（远场中文最准、首句约 `0.5s` 起播、音色自然温柔）
- **模式 B（100% 纯本地离线）**：HA 自带 **Whisper + Piper**（不填 `qwen_tts_key` 与 `qwen_asr_model` 即可自动切换）

---

## 第一步：在 Home Assistant 获取 3 个参数

### 1. HA 地址（`ha_url`）
就是你平时浏览器打开 HA 的局域网地址（**不要带末尾斜杠**），例如：
```text
http://192.168.1.100:8123
```

### 2. 长期访问令牌（`ha_token`）
1. 登录 Home Assistant → 点击左下角你的 **头像 / 用户名**
2. 切到 **「安全性」** 标签页
3. 拉到最底部 **「长期访问令牌」→「创建令牌」**
4. 名称填 `dingdong-mini2`，复制生成的那串令牌（仅显示一次，请妥善保存）

### 3. 语音助手管道 ID（`pipeline_id`，作为本地 Whisper/Piper 兜底）
1. 在 HA 打开 **「设置 → 语音助手」**
2. 新增或选择一个管道，确认：
   - **对话代理**：你的对话代理（例如 `Extended OpenAI Conversation`）
   - **语音转文字**：`faster-whisper`
   - **文字转语音**：`Piper`
3. 若走模式 A（直连百炼），`pipeline_id` 主要用于断网兜底；可以通过 HA WebSocket `assist_pipeline/pipeline/list` 查到，或者留空 `""` 让 HA 自动使用**首选（默认）语音助手管道**。

---

## 第二步：配置 HA 加载项与对话代理

### 1. 开启 Whisper & Piper 开机自启（本地兜底 / 纯本地模式必备）
1. **设置 → 加载项 → Whisper（`faster-whisper`）** → 打开 **「开机时启动」** 和 **「看门狗」**
2. **设置 → 加载项 → Piper** → 同样打开 **「开机时启动」** 和 **「看门狗」**

### 2. 安装并配置 `Extended OpenAI Conversation`（可选，也可以用其他对话代理）
- **如果使用 `Extended OpenAI Conversation`**：
  - 将模型设为 **`qwen3.8-flash`**（注：`qwen-flash` 将于 `2027-03-01` 下架），`max_tokens` 设为 **`160`**；
  - 参考 [configs/extended_openai_prompt.md](../configs/extended_openai_prompt.md)，把里面的 `weather.YOUR_HOME` 替换成你自己的天气实体 ID（在 HA **开发者工具 → 状态** 搜索 `weather.` 就能看到）；
  - **关键点**：`functions` 里的 `get_weather_forecast` 必须使用 `response_variable: _function_result`，否则大模型拿不到明日/后天预报数据；
  - 在你的 Prompt 里把家里的灯、开关、空调、窗帘等常用设备实体 ID 写清楚（控制准确率最高）。
- **如果使用其他对话代理**（如 HA 内置 `conversation.home_assistant`、OpenAI、Ollama、Gemini 等）：
  - 在 `ha-assist.json` 里把 `ha_agent_id` 改成你自己的对话代理实体 ID（在 **开发者工具 → 状态** 搜索 `conversation.` 即可看到）。

### 3. 暴露天气与常用实体给 Assist
1. **设置 → 语音助手 → 暴露**
2. 勾选你的 `weather.*` 天气实体以及需要语音控制的设备实体。

---

## 第三步：配置阿里云百炼 Qwen 3.1（模式 A 推荐）

1. 登录阿里云百炼控制台（华北 2 - 北京），创建业务空间并创建 API Key（记下你的 **业务空间专属 Base URL** 和 **API Key**）。
2. 进入 **设置 → 业务空间管理 → 你的业务空间 → 模型权限流控设置**，打开以下 3 个模型的 **「模型调用」** 开关：
   - 对话：`qwen3.8-flash`
   - 语音识别（筛选「语音-语音识别」）：`qwen-audio-3.1-asr-flash`
   - 语音合成（筛选「语音-语音合成」）：`qwen-audio-3.1-tts-flash`
3. 常用 `v3.1` 音色（填入 `qwen_tts_voice`）：
   - `longxiaoxia_v3.1`（温柔女声，默认）
   - `longxiaochun_v3.1`（自然女声）
   - `longyue_v3.1`（明快女声）
   - `longanhuan_v3.1`（舒缓女声）
   - `longshuo_v3.1`（沉稳男声）

> **注意**：`Serena` 不适用于 `qwen-audio-3.1-tts-flash`，会报错 `400 Engine error [411]`。

---

## 第四步：填写音箱配置文件 `/data/opt/ha-assist.json`

参考 [configs/ha-assist.example.json](../configs/ha-assist.example.json)：

- **模式 A（推荐：全栈 Qwen 3.1 + 本地 Whisper/Piper 兜底）**：填入 `ha_url`、`ha_token`、`ha_agent_id`、`qwen_tts_key`、`qwen_tts_base_url`、`qwen_asr_model`、`qwen_tts_model`、`qwen_tts_voice`。
- **模式 B（100% 纯本地离线）**：把 `qwen_tts_key` 和 `qwen_asr_model` 留空 `""`，程序会自动走 HA `assist_pipeline/run`（Whisper + 你的对话代理 + Piper）。

保存后务必设置权限：`chmod 600 /data/opt/ha-assist.json`，并重启 `ha-assist`：
```sh
killall ha-assist 2>/dev/null || true
sleep 0.5
nohup /data/opt/ha-assist run >/dev/null 2>&1 </dev/null &
```

---

## 第五步：把音箱放到 Home Assistant 仪表盘

`ha-assist` 启动后会自动向 HA 推送以下 **4 个实时实体**（无需改 `configuration.yaml`）：
- `sensor.dingdong_mini2_state`（待机 / 聆听中 / 思考中 / 播报中 / 已静音；属性含 IP、Wi-Fi、音色、内存、耗时）
- `sensor.dingdong_mini2_volume`（音量 `%`）
- `sensor.dingdong_mini2_last_heard`（最后识别内容）
- `sensor.dingdong_mini2_last_reply`（最后回复内容）

把 [configs/HA_DASHBOARD_CARD.yaml](../configs/HA_DASHBOARD_CARD.yaml) 复制到 HA：**编辑仪表盘 → 添加卡片 → 手动输入** 即可显示。

### 在 HA 自动化/脚本里控制音箱
无需改 `configuration.yaml`，直接在 HA 动作里发送事件 `dingdong_mini2_cmd`：
- 主动播报：`{"action": "speak", "text": "欢迎回家"}`
- 调整音量：`{"action": "volume", "level": 60}`
- 静音开关：`{"action": "mute", "on": true}`（不传 `on` 则自动切换）
- 其他动作：`wake`、`stop`、`chime`

也可以直接调用局域网 HTTP 接口（端口 `8090`）：
- `GET http://<SPEAKER_IP>:8090/status`
- `GET http://<SPEAKER_IP>:8090/log`
- `GET http://<SPEAKER_IP>:8090/speak?text=你好`
- `GET http://<SPEAKER_IP>:8090/volume?level=60`
- `GET http://<SPEAKER_IP>:8090/mute?on=1|0`
- `GET http://<SPEAKER_IP>:8090/wake` / `/stop` / `/chime`

---

## 常见问题与调参

- **唤醒不灵敏 / 误唤醒**：编辑 `/data/opt/ha-assist.json` 中的 `wake_thresh`（默认 `24.8`；越低越严格，越高越灵敏）和 `mic_db_thresh`（默认 `-44.0` dB）。
- **语音打断难触发 / 误打断**：看 `http://<SPEAKER_IP>:8090/log` 里的 `barge mel: minRaw=... minSup=...`，调整 `barge_thresh`（默认 `25.6`）。
- **其他家人也要唤醒**：本地 MFCC+DTW 声纹模板匹配主要匹配录制者音色；可让家人补录或按音箱顶部 **O 键 / 麦克风键** 直接唤醒。
- **安全建议**：SSH 登录后用 `passwd` 改掉默认密码 `dingdong`；并在路由器后台为音箱 MAC 绑定固定 IP。
