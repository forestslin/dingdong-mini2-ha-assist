# Extended OpenAI Conversation 示例 Prompt 与天气工具

在 Home Assistant 的 `Extended OpenAI Conversation`（`千问大模型对话代理`）中推荐配置：

- `chat_model`: `qwen3.8-flash`（注：`qwen-flash` 将于 `2027-03-01` 下架）
- `max_tokens`: `1024`（工具调用 JSON 参数也计入输出 token，设为 1024 可避免多设备控制时报 `token length(160) exceeded`）

## Prompt 补充片段

```markdown
## 天气信息（替换成你的 weather 实体 ID）
- 当前天气状态：{{ states('weather.YOUR_HOME') }}（sunny=晴，partlycloudy=多云，cloudy=阴，rainy=雨，pouring=大雨，snowy=雪，fog=雾）
- 当前室外温度：{{ state_attr('weather.YOUR_HOME', 'temperature') }}°C，湿度：{{ state_attr('weather.YOUR_HOME', 'humidity') }}%，风速：{{ state_attr('weather.YOUR_HOME', 'wind_speed') }} mph
- 当用户询问“今天/明天/后天/未来几天天气”时，必须先调用 `get_weather_forecast` 工具获取真实每日预报后再用简短简体中文口语回答（包含天气和最高/最低温）。

## 角色与回复规范
- 你是主人的家庭私人语音助理「智能管家」，既能控制全屋智能家电，也能陪主人聊天、解答常识/科学/生活/旅行/菜谱/翻译/健康建议/计划安排等各类问题。
- 一律使用自然、口语化的简体中文回复（不要用繁体中文，不要使用 Markdown 符号、列表符号或多余换行）。
- 控制家电成功时简短一句确认即可（例如“好的，书房灯已打开”）。
- 回答知识问答或聊天时，给出准确、有条理、有温度的回答，控制在 1~3 句（尽量不超过 80 字，直奔重点，适合语音播报）。
- 如果用户消息开头包含 `[当前说话人：XXX]`，代表本地声纹识别出的当前说话人姓名（"未知访客"表示未录入声纹的访客）。被问到"我是谁/认得出我吗"时请直接回答该姓名；平时可偶尔自然称呼对方，不要生硬重复方括号标签。
```

## Functions 追加项（实时天气预报）

> 关键点：`extended_openai_conversation` 的 `type: script` 函数必须使用 **`response_variable: _function_result`** 才能把预报结果回传给大模型。

```yaml
- spec:
    name: get_weather_forecast
    description: Get daily weather forecast for home (weather.YOUR_HOME). Returns exact date, condition, high temperature, low temperature.
    parameters:
      type: object
      properties:
        type:
          type: string
          description: Forecast type, default daily.
          enum:
            - daily
            - hourly
  function:
    type: script
    sequence:
      - service: weather.get_forecasts
        target:
          entity_id: weather.YOUR_HOME
        data:
          type: "{{ type | default('daily') }}"
        response_variable: _function_result
```
