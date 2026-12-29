package main

const webAdminHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>叮咚 mini2 · 智能管家后台</title>
<style>
  :root {
    --bg: #f4f6fb; --card: #ffffff; --text: #1b2230; --muted: #667085;
    --line: #e4e8f1; --primary: #2563eb; --primary-h: #1d4ed8;
    --danger: #dc2626; --ok: #059669; --warn: #d97706;
  }
  * { box-sizing: border-box; }
  body {
    margin: 0; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
    background: var(--bg); color: var(--text); line-height: 1.5;
  }
  .wrap { max-width: 820px; margin: 0 auto; padding: 16px; }
  header {
    display: flex; justify-content: space-between; align-items: center; gap: 12px;
    margin-bottom: 14px; flex-wrap: wrap;
  }
  h1 { font-size: 20px; margin: 0; }
  .badge {
    display: inline-flex; align-items: center; gap: 6px; padding: 4px 12px;
    border-radius: 999px; font-size: 13px; font-weight: 600; background: #e0e7ff; color: #1e40af;
  }
  .badge.ok { background: #d1fae5; color: #065f46; }
  .badge.mute { background: #fee2e2; color: #991b1b; }
  .card {
    background: var(--card); border: 1px solid var(--line); border-radius: 14px;
    padding: 16px; margin-bottom: 14px; box-shadow: 0 2px 8px rgba(15,23,42,.04);
  }
  .card h2 { font-size: 15px; margin: 0 0 12px; display: flex; justify-content: space-between; align-items: center; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 10px; }
  .kv { background: #f8fafc; border-radius: 10px; padding: 10px 12px; }
  .kv .k { font-size: 12px; color: var(--muted); }
  .kv .v { font-size: 14px; font-weight: 600; word-break: break-all; }
  .row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; margin-top: 10px; }
  button {
    border: 0; border-radius: 10px; padding: 9px 14px; font-size: 14px; font-weight: 500;
    background: var(--primary); color: #fff; cursor: pointer; transition: .15s;
  }
  button:hover { background: var(--primary-h); }
  button.sec { background: #eef2ff; color: #1e3a8a; }
  button.sec:hover { background: #e0e7ff; }
  button.warn { background: #fef3c7; color: #92400e; }
  button.danger { background: #fee2e2; color: #991b1b; }
  button.sm { padding: 4px 10px; font-size: 12px; border-radius: 8px; }
  button:disabled { opacity: .55; cursor: not-allowed; }
  input[type=text], input[type=number], select {
    border: 1px solid var(--line); border-radius: 10px; padding: 8px 11px;
    font-size: 14px; background: #fff; color: var(--text);
  }
  input[type=text] { flex: 1; min-width: 180px; }
  input[type=range] { flex: 1; min-width: 140px; }
  .tmpl-list { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 8px; }
  .tmpl {
    display: inline-flex; align-items: center; gap: 8px; padding: 6px 10px;
    background: #f1f5f9; border-radius: 10px; font-size: 13px;
  }
  .msg {
    margin-top: 10px; padding: 9px 12px; border-radius: 10px; font-size: 13px;
    background: #eff6ff; color: #1e3a8a; display: none;
  }
  .msg.show { display: block; }
  .msg.err { background: #fef2f2; color: #991b1b; }
  .msg.ok { background: #ecfdf5; color: #065f46; }
  pre {
    background: #0f172a; color: #e2e8f0; padding: 12px; border-radius: 10px;
    font-size: 12px; overflow-x: auto; max-height: 280px; margin: 0; white-space: pre-wrap;
  }
  label.fld { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--muted); min-width: 135px; }
  .hint { font-size: 12px; color: var(--muted); margin-top: 6px; }
</style>
</head>
<body>
<div class="wrap">
  <header>
    <div>
      <h1 id="pageTitle">叮咚 mini2 · 智能管家后台</h1>
      <div class="hint" id="sub">加载中…</div>
      <div class="tmpl-list" id="peerLinks" style="margin-top:6px"></div>
    </div>
    <span class="badge" id="stateBadge">连接中…</span>
  </header>

  <div class="card">
    <h2>实时状态 <button class="sec sm" onclick="refreshAll()">刷新</button></h2>
    <div class="grid">
      <div class="kv"><div class="k">IP / Wi-Fi</div><div class="v" id="kvNet">-</div></div>
      <div class="kv"><div class="k">最后说话人</div><div class="v" id="kvSpeaker">暂无</div></div>
      <div class="kv"><div class="k">可用内存</div><div class="v" id="kvMem">-</div></div>
      <div class="kv"><div class="k">最后延迟</div><div class="v" id="kvTurn">-</div></div>
    </div>
    <div class="kv" style="margin-top:10px"><div class="k">最后识别</div><div class="v" id="kvHeard">暂无</div></div>
    <div class="kv" style="margin-top:8px"><div class="k">最后回复</div><div class="v" id="kvReply">暂无</div></div>
  </div>

  <div class="card">
    <h2>快捷控制</h2>
    <div class="row">
      <span style="font-size:13px;color:var(--muted);min-width:68px">音量 <b id="volLabel">55</b>%</span>
      <input type="range" id="volRange" min="5" max="100" value="55" oninput="volLabel.textContent=this.value" onchange="setVol(this.value)">
      <button class="sec" id="btnMute" onclick="toggleMute()">静音</button>
      <button onclick="api('/wake')">唤醒对话</button>
      <button class="danger" onclick="api('/stop')">停止</button>
      <button class="sec" onclick="api('/chime')">提示音</button>
    </div>
    <div class="row">
      <input type="text" id="speakTxt" placeholder="输入文字让音箱立即播报…" onkeydown="if(event.key==='Enter')doSpeak()">
      <button onclick="doSpeak()">本机播报</button>
      <button class="sec" onclick="doBroadcast()">全屋广播</button>
    </div>
  </div>

  <div class="card">
    <h2>闹钟 / 倒计时 / 提醒 <button class="danger sm" id="btnStopRing" style="display:none" onclick="stopAlarm()">停止响铃</button></h2>
    <div id="alarmList"><span class="hint">加载中…</span></div>
    <div class="row" style="margin-top:12px">
      <select id="almMode" onchange="onAlarmModeChange()">
        <option value="once">单次闹钟</option>
        <option value="daily">每天重复</option>
        <option value="weekdays">工作日</option>
        <option value="timer">倒计时</option>
      </select>
      <input type="text" id="almTime" value="07:30" placeholder="HH:MM" style="max-width:96px;flex:0">
      <input type="number" id="almMin" value="5" min="1" max="1440" placeholder="分钟" style="max-width:86px;display:none">
      <input type="text" id="almLabel" placeholder="提醒内容，如：起床 / 关火 / 吃药">
      <button onclick="addAlarm()">添加</button>
    </div>
    <div class="hint">支持直接喊音箱定闹钟或倒计时（如“10分钟后提醒我关火”、“明早7点半叫我起床”）；响铃时按顶部 <b>O / 麦键</b> 或点击「停止响铃」即可停音。</div>
    <div class="msg" id="almMsg"></div>
  </div>

  <div class="card">
    <h2>声纹识别（说话后自动认出我是谁）</h2>
    <div class="tmpl-list" id="spkList"><span class="hint">加载中…</span></div>
    <div class="row" style="margin-top:12px">
      <input type="text" id="spkName" placeholder="输入姓名或称呼，如：爸爸 / 妈妈 / 小明">
      <button id="btnSpkEnroll" onclick="enrollSpeaker(null, false)">录入声纹</button>
      <button class="sec" id="btnSpkTest" onclick="testSpeaker()">测试认人</button>
    </div>
    <div class="hint">点击「录入声纹」后，听到「滴滴」提示音且蓝灯亮起时，用<strong>自然语速</strong>朗读一句完整的话（约 3~5 秒），例如：<em>“今天天气真不错，智能管家帮我看看客厅的温度和湿度”</em>。每人可点「追加」多录几段，识别更稳！</div>
    <div class="msg" id="spkMsg"></div>
  </div>

  <div class="card">
    <h2>唤醒词模板管理（支持给家人直接追加录制）</h2>
    <div class="tmpl-list" id="tmplList"><span class="hint">加载中…</span></div>
    <div class="row" style="margin-top:12px">
      <label class="fld" style="flex-direction:row;align-items:center;gap:6px;min-width:auto">
        录制条数
        <select id="enrollCount">
          <option value="1">1 条</option>
          <option value="2">2 条</option>
          <option value="3" selected>3 条（推荐家人）</option>
          <option value="4">4 条（推荐重录）</option>
        </select>
      </label>
      <button id="btnAdd" onclick="startEnroll(true)">+ 追加录制（保留已有）</button>
      <button class="warn" id="btnReplace" onclick="startEnroll(false)">重新录制全部</button>
    </div>
    <div class="hint">点击录制后，听到音箱「滴滴」提示音且蓝灯亮起时，用<strong>平时自然语速</strong>说「智能管家」。录完自动热重载生效，无需重启！</div>
    <div class="msg" id="enrollMsg"></div>
  </div>

  <div class="card">
    <h2>音色与灵敏度设置</h2>
    <div class="row">
      <label class="fld">TTS 音色 (Qwen 3.1)
        <select id="cfgVoice">
          <option value="longxiaoxia_v3.1">longxiaoxia_v3.1（温柔女声）</option>
          <option value="longxiaochun_v3.1">longxiaochun_v3.1（自然女声）</option>
          <option value="longyue_v3.1">longyue_v3.1（明快女声）</option>
          <option value="longanhuan_v3.1">longanhuan_v3.1（舒缓女声）</option>
          <option value="longshuo_v3.1">longshuo_v3.1（沉稳男声）</option>
        </select>
      </label>
      <label class="fld">自定义 / 复刻 voice_id（可选）
        <input type="text" id="cfgVoiceCustom" placeholder="留空则使用左侧下拉音色">
      </label>
      <label class="fld">语速 rate (0.5~2.0)
        <input type="number" step="0.05" min="0.5" max="2.0" id="cfgTTSRate">
      </label>
      <label class="fld">唤醒阈值 wake_thresh
        <input type="number" step="0.1" id="cfgWake">
      </label>
      <label class="fld">打断阈值 barge_thresh
        <input type="number" step="0.1" id="cfgBarge">
      </label>
      <label class="fld">拾音门限 mic_db_thresh
        <input type="number" step="0.5" id="cfgMicDB">
      </label>
      <label class="fld">声纹阈值 speaker_thresh
        <input type="number" step="1" min="30" max="95" id="cfgSpkThresh">
      </label>
    </div>
    <div class="row">
      <label style="font-size:13px;display:inline-flex;align-items:center;gap:6px">
        <input type="checkbox" id="cfgSpkEn" checked> 启用声纹识别
      </label>
      <label style="font-size:13px;display:inline-flex;align-items:center;gap:6px">
        <input type="checkbox" id="cfgSpkInj" checked> 将说话人姓名传给大模型
      </label>
      <label style="font-size:13px;display:inline-flex;align-items:center;gap:6px">
        <input type="checkbox" id="cfgFollowUp"> 开启连续对话（默认关闭，仅播放音乐二次确认时自动追问一次）
      </label>
    </div>
    <div class="row">
      <button onclick="saveSettings()">保存并立即生效</button>
      <span class="hint">提示：声纹阈值越高越严格（不容易误认，但也更容易判定为未知访客）；默认 65。</span>
    </div>
    <div class="msg" id="cfgMsg"></div>
  </div>

  <div class="card">
    <h2>运行日志
      <span>
        <label style="font-size:12px;font-weight:400;color:var(--muted);margin-right:8px">
          <input type="checkbox" id="autoLog" checked> 自动刷新
        </label>
        <button class="sec sm" onclick="loadLog()">刷新日志</button>
      </span>
    </h2>
    <pre id="logBox">加载中…</pre>
  </div>
</div>

<script>
const $ = id => document.getElementById(id);
let curMuted = false;
let settingsLoaded = false;

function showMsg(el, text, cls) {
  el.textContent = text;
  el.className = 'msg show ' + (cls || '');
}

async function api(url, opts) {
  const r = await fetch(url, opts);
  const txt = await r.text();
  try { return { ok: r.ok, data: JSON.parse(txt) }; }
  catch { return { ok: r.ok, data: txt }; }
}

async function loadStatus() {
  const res = await api('/status');
  if (!res.ok) return;
  const s = res.data;
  const title = s.friendly_name ? ('叮咚 mini2 · ' + s.friendly_name + (s.room ? '（' + s.room + '）' : '')) : '叮咚 mini2 · 智能管家后台';
  $('pageTitle').textContent = title;
  document.title = title;
  const roonTxt = (s.roon && s.roon.connected) ? (' · Roon已连(' + (s.roon.playing ? '播放中' : (s.roon.paused ? '已暂停' : '就绪')) + ')') : (s.roon && s.roon.enabled ? ' · Roon搜索中' : '');
  $('sub').textContent = (s.device_model || 'DingDong mini2') + ' · ' + (s.tts_model || '') + ' · ' + (s.tts_voice || '') + roonTxt;
  const pbox = $('peerLinks');
  const peers = s.peers || [];
  if (peers.length) {
    pbox.innerHTML = '';
    peers.forEach(p => {
      const a = document.createElement('a');
      a.href = p.url;
      a.target = '_blank';
      a.className = 'tmpl';
      a.style.textDecoration = 'none';
      a.style.color = '#1e40af';
      a.textContent = '联动：' + (p.name || p.id) + (p.room ? ' (' + p.room + ')' : '') + ' ↗';
      pbox.appendChild(a);
    });
  } else {
    pbox.innerHTML = '';
  }
  const b = $('stateBadge');
  b.textContent = s.state || '未知';
  b.className = 'badge ' + (s.muted ? 'mute' : (s.state === '待机' ? 'ok' : ''));
  $('kvNet').textContent = (s.ip || '-') + ' / ' + (s.ssid || '-');
  $('kvSpeaker').textContent = s.last_speaker ? (s.last_speaker + (s.last_speaker_conf ? ' (' + s.last_speaker_conf + '%)' : '')) : '暂无';
  $('kvMem').textContent = (s.mem_free_mb ?? '-') + ' MB';
  $('kvTurn').textContent = s.last_turn_ms ? (s.last_turn_ms + ' ms') : '-';
  $('kvHeard').textContent = s.last_heard || '暂无';
  $('kvReply').textContent = s.last_reply || '暂无';
  $('volRange').value = s.volume || 55;
  $('volLabel').textContent = s.volume || 55;
  curMuted = !!s.muted;
  $('btnMute').textContent = curMuted ? '取消静音' : '静音';
  $('btnMute').className = curMuted ? 'warn' : 'sec';
}

async function loadTemplates() {
  const res = await api('/templates');
  if (!res.ok) return;
  const list = res.data.templates || [];
  const box = $('tmplList');
  if (!list.length) {
    box.innerHTML = '<span class="hint">还没有任何唤醒词模板，请点击下方「追加录制」。</span>';
    return;
  }
  box.innerHTML = '';
  list.forEach(t => {
    const el = document.createElement('span');
    el.className = 'tmpl';
    el.innerHTML = '<b>#' + (t.index + 1) + '</b> ' + t.frames + ' 帧 (' + (t.frames * 0.01).toFixed(2) + 's) ';
    const del = document.createElement('button');
    del.className = 'danger sm';
    del.textContent = '删除';
    del.onclick = () => delTemplate(t.index);
    el.appendChild(del);
    box.appendChild(el);
  });
}

async function delTemplate(idx) {
  if (!confirm('确定删除模板 #' + (idx + 1) + ' 吗？')) return;
  const res = await api('/templates/delete?index=' + idx, { method: 'POST' });
  if (res.ok) {
    showMsg($('enrollMsg'), '已删除模板，剩余 ' + res.data.total + ' 条并已热重载。', 'ok');
    loadTemplates();
  } else {
    showMsg($('enrollMsg'), '删除失败：' + (res.data.error || res.data), 'err');
  }
}

async function startEnroll(append) {
  if (!append && !confirm('确定清空现有模板并重新录制全部吗？')) return;
  const cnt = parseInt($('enrollCount').value, 10) || 2;
  $('btnAdd').disabled = true;
  $('btnReplace').disabled = true;
  showMsg($('enrollMsg'), '正在启动录制… 听到音箱「滴滴」提示音后请说「智能管家」（共 ' + cnt + ' 条）', '');
  const res = await api('/enroll?count=' + cnt + '&append=' + (append ? '1' : '0'), { method: 'POST' });
  $('btnAdd').disabled = false;
  $('btnReplace').disabled = false;
  if (res.ok && !res.data.error) {
    const d = res.data;
    showMsg($('enrollMsg'), '录制完成！新增 ' + d.added + ' 条（帧数：' + (d.frames || []).join(', ') + '），当前共 ' + d.total + ' 条，已自动热重载生效！', 'ok');
    loadTemplates();
    loadStatus();
  } else {
    showMsg($('enrollMsg'), '录制失败：' + (res.data.error || res.data), 'err');
  }
}

function onAlarmModeChange() {
  const isT = $('almMode').value === 'timer';
  $('almTime').style.display = isT ? 'none' : '';
  $('almMin').style.display = isT ? '' : 'none';
}

function fmtRem(sec) {
  if (sec <= 0) return '即将响铃';
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  if (h > 0) return h + '小时' + m + '分';
  if (m > 0) return m + '分' + (s > 0 ? s + '秒' : '');
  return s + '秒';
}

async function loadAlarms() {
  const res = await api('/alarms');
  if (!res.ok) return;
  const list = res.data.alarms || [];
  const ringing = !!res.data.ringing;
  $('btnStopRing').style.display = ringing ? '' : 'none';
  const box = $('alarmList');
  if (!list.length) {
    box.innerHTML = '<span class="hint">暂无闹钟或倒计时。</span>';
    return;
  }
  box.innerHTML = '';
  const modeLabel = { once: '单次', daily: '每天', weekdays: '工作日', timer: '倒计时' };
  list.forEach(a => {
    const row = document.createElement('div');
    row.className = 'tmpl';
    row.style.margin = '4px 6px 4px 0';
    const b = document.createElement('b');
    b.textContent = a.time_str + ' ';
    row.appendChild(b);
    row.appendChild(document.createTextNode('[' + (modeLabel[a.mode] || a.mode) + '] ' + a.label + (a.enabled && a.remaining_sec > 0 ? '（' + fmtRem(a.remaining_sec) + '后）' : (a.enabled ? '' : '（已停用）')) + ' '));
    if (a.mode !== 'timer') {
      const tg = document.createElement('button');
      tg.className = (a.enabled ? 'warn' : 'sec') + ' sm';
      tg.textContent = a.enabled ? '停用' : '启用';
      tg.onclick = async () => { await api('/alarms/toggle?id=' + encodeURIComponent(a.id) + '&enabled=' + (a.enabled ? '0' : '1'), { method: 'POST' }); loadAlarms(); };
      row.appendChild(tg);
    }
    const del = document.createElement('button');
    del.className = 'danger sm';
    del.textContent = '删除';
    del.onclick = async () => { await api('/alarms/delete?id=' + encodeURIComponent(a.id), { method: 'POST' }); loadAlarms(); };
    row.appendChild(del);
    box.appendChild(row);
  });
}

async function addAlarm() {
  const mode = $('almMode').value;
  const label = $('almLabel').value.trim();
  const payload = { mode, label };
  if (mode === 'timer') {
    const mins = parseFloat($('almMin').value);
    if (!mins || mins <= 0) { showMsg($('almMsg'), '请输入有效分钟数！', 'err'); return; }
    payload.seconds = Math.round(mins * 60);
  } else {
    payload.time = $('almTime').value.trim();
  }
  const res = await api('/alarms/add', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });
  if (res.ok && !res.data.error) {
    showMsg($('almMsg'), '已添加：' + (res.data.alarm.label || '') + '！', 'ok');
    $('almLabel').value = '';
    loadAlarms();
  } else {
    showMsg($('almMsg'), '添加失败：' + (res.data.error || res.data), 'err');
  }
}

async function stopAlarm() {
  await api('/alarms/stop', { method: 'POST' });
  loadAlarms();
}

async function loadSpeakers() {
  const res = await api('/speakers');
  if (!res.ok) return;
  const list = res.data.speakers || [];
  const box = $('spkList');
  if (!list.length) {
    box.innerHTML = '<span class="hint">还没有录入任何声纹，在下方输入你的名字即可录入。</span>';
    return;
  }
  box.innerHTML = '';
  list.forEach(p => {
    const el = document.createElement('span');
    el.className = 'tmpl';
    const b = document.createElement('b');
    b.textContent = p.name;
    el.appendChild(b);
    el.appendChild(document.createTextNode(' ' + p.samples + '段 · ' + p.duration_sec + 's' + (p.f0_hz ? ' · ' + Math.round(p.f0_hz) + 'Hz' : '') + ' '));
    const add = document.createElement('button');
    add.className = 'sec sm';
    add.textContent = '追加';
    add.onclick = () => enrollSpeaker(p.name, true);
    const del = document.createElement('button');
    del.className = 'danger sm';
    del.textContent = '删除';
    del.onclick = () => delSpeaker(p.name);
    el.appendChild(add);
    el.appendChild(del);
    box.appendChild(el);
  });
}

async function enrollSpeaker(nameArg, appendSample) {
  const name = (nameArg || $('spkName').value || '').trim();
  if (!name) {
    showMsg($('spkMsg'), '请先输入姓名或称呼！', 'err');
    return;
  }
  $('btnSpkEnroll').disabled = true;
  $('btnSpkTest').disabled = true;
  showMsg($('spkMsg'), '正在为「' + name + '」录制声纹… 听到音箱「滴滴」且蓝灯亮起后，请自然朗读一整句话（约 3~5 秒）！', '');
  const res = await api('/speakers/enroll?name=' + encodeURIComponent(name) + '&append=' + (appendSample ? '1' : '0'), { method: 'POST' });
  $('btnSpkEnroll').disabled = false;
  $('btnSpkTest').disabled = false;
  if (res.ok && !res.data.error) {
    const d = res.data;
    showMsg($('spkMsg'), '声纹录入成功！' + d.name + '（共 ' + d.samples + ' 段 / ' + d.duration_sec + 's / 基频 ' + Math.round(d.f0_hz || 0) + 'Hz），已立即生效！', 'ok');
    if (!appendSample) $('spkName').value = '';
    loadSpeakers();
    loadStatus();
  } else {
    showMsg($('spkMsg'), '录入失败：' + (res.data.error || res.data), 'err');
  }
}

async function delSpeaker(name) {
  if (!confirm('确定删除「' + name + '」的声纹吗？')) return;
  const res = await api('/speakers/delete?name=' + encodeURIComponent(name), { method: 'POST' });
  if (res.ok) {
    showMsg($('spkMsg'), '已删除「' + name + '」的声纹。', 'ok');
    loadSpeakers();
    loadStatus();
  } else {
    showMsg($('spkMsg'), '删除失败：' + (res.data.error || res.data), 'err');
  }
}

async function testSpeaker() {
  $('btnSpkEnroll').disabled = true;
  $('btnSpkTest').disabled = true;
  showMsg($('spkMsg'), '正在测试认人… 听到「滴滴」且蓝灯亮起后，随便说一句话！', '');
  const res = await api('/speakers/test', { method: 'POST' });
  $('btnSpkEnroll').disabled = false;
  $('btnSpkTest').disabled = false;
  if (res.ok && !res.data.error) {
    const d = res.data;
    const cands = (d.candidates || []).map(c => c.name + ':' + c.score + '%(ΔF0=' + c.f0_semi + 'st)').join('，');
    showMsg($('spkMsg'), '识别结果：' + d.name + '（置信度 ' + d.confidence + '%，基频 ' + Math.round(d.f0_hz || 0) + 'Hz，耗时 ' + d.elapsed_ms + 'ms）' + (cands ? '｜对比：' + cands : ''), d.matched ? 'ok' : '');
    loadStatus();
  } else {
    showMsg($('spkMsg'), '测试失败：' + (res.data.error || res.data), 'err');
  }
}

async function loadSettings() {
  const res = await api('/settings');
  if (!res.ok) return;
  const s = res.data;
  const v = s.qwen_tts_voice || 'longxiaoxia_v3.1';
  const sel = $('cfgVoice');
  const customs = Array.isArray(s.custom_voices) ? s.custom_voices : [];
  customs.forEach(cv => {
    if (!cv || !cv.id) return;
    if (!Array.from(sel.options).some(o => o.value === cv.id)) {
      const opt = document.createElement('option');
      opt.value = cv.id;
      opt.textContent = (cv.name || cv.id) + '（专属复刻音色）';
      sel.appendChild(opt);
    }
  });
  let found = Array.from(sel.options).some(o => o.value === v);
  if (!found && v) {
    const opt = document.createElement('option');
    opt.value = v;
    opt.textContent = '专属复刻音色 (' + v.slice(-8) + ')';
    sel.appendChild(opt);
  }
  sel.value = v;
  $('cfgVoiceCustom').value = '';
  $('cfgTTSRate').value = s.qwen_tts_rate ?? 1.0;
  $('cfgWake').value = s.wake_thresh ?? 24.8;
  $('cfgBarge').value = s.barge_thresh ?? 25.6;
  $('cfgMicDB').value = s.mic_db_thresh ?? -44.0;
  $('cfgSpkThresh').value = s.speaker_thresh ?? 65;
  $('cfgSpkEn').checked = s.speaker_enabled !== false;
  $('cfgSpkInj').checked = s.speaker_inject !== false;
  $('cfgFollowUp').checked = !!s.follow_up_enabled;
  settingsLoaded = true;
}

async function saveSettings() {
  const customVoice = $('cfgVoiceCustom').value.trim();
  const chosenVoice = customVoice || $('cfgVoice').value;
  const body = {
    qwen_tts_voice: chosenVoice,
    qwen_tts_rate: parseFloat($('cfgTTSRate').value),
    wake_thresh: parseFloat($('cfgWake').value),
    barge_thresh: parseFloat($('cfgBarge').value),
    mic_db_thresh: parseFloat($('cfgMicDB').value),
    speaker_thresh: parseFloat($('cfgSpkThresh').value),
    speaker_enabled: $('cfgSpkEn').checked,
    speaker_inject: $('cfgSpkInj').checked,
    follow_up_enabled: $('cfgFollowUp').checked,
  };
  const res = await api('/settings', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (res.ok && !res.data.error) {
    showMsg($('cfgMsg'), '已保存并立即生效！', 'ok');
    loadStatus();
  } else {
    showMsg($('cfgMsg'), '保存失败：' + (res.data.error || res.data), 'err');
  }
}

async function setVol(v) {
  await api('/volume?level=' + v);
  loadStatus();
}

async function toggleMute() {
  await api('/mute?on=' + (curMuted ? '0' : '1'));
  loadStatus();
}

async function doSpeak() {
  const t = $('speakTxt').value.trim();
  if (!t) return;
  await api('/speak?text=' + encodeURIComponent(t));
  $('speakTxt').value = '';
  setTimeout(loadStatus, 400);
}

async function doBroadcast() {
  const t = $('speakTxt').value.trim();
  if (!t) return;
  await api('/broadcast?text=' + encodeURIComponent(t));
  $('speakTxt').value = '';
  setTimeout(loadStatus, 400);
}

async function loadLog() {
  const res = await fetch('/log');
  if (!res.ok) return;
  const box = $('logBox');
  box.textContent = await res.text();
  box.scrollTop = box.scrollHeight;
}

async function refreshAll() {
  await Promise.all([loadStatus(), loadAlarms(), loadSpeakers(), loadTemplates(), loadLog(), settingsLoaded ? Promise.resolve() : loadSettings()]);
}

refreshAll();
setInterval(() => { loadStatus(); loadAlarms(); if ($('autoLog').checked) loadLog(); }, 3000);
</script>
</body>
</html>`
