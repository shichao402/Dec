package agent

// 管理面的脚本（需求 14.1、14.2、14.3）。
//
// 全部逻辑都在这一个常量里，不拆模块、不引构建工具：代理是下载即跑的单文件
// 程序，页面必须能离线打开。离线时也要能看，所以所有请求失败都只降级成
// “读不到”，不阻塞界面。
//
// 三条贯穿全篇的约束：
//
//  1. 所有写操作都先弹二次确认，确认框里写明将要发生什么（需求 14.3）；
//  2. 明文只在显式点击“查看”后出现，且必须填理由，理由会进审计（需求 8.6）；
//  3. 页面自己不做权限判断，只按服务端返回的错误展示——权限的判定点在服务端，
//     在浏览器里复制一份规则只会让两边慢慢走偏。
const adminJS = `'use strict';

const $ = (id) => document.getElementById(id);

// 当前选中的 bundle 与它的完整内容。保存单个文件时要把整包写回，
// 因为 write_asset 是整体替换语义。
let currentBundle = null;
let currentAsset = null;

// ---------- 基础设施 ----------

// api 走本机代理的管理面转发，来源由入口固定为 admin。
//
// 这样页面自己不需要任何凭据：设备身份在代理里，浏览器只是个显示器。
async function api(method, payload) {
  const r = await fetch('/api/call', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ method: method, payload: payload || {} })
  });
  let data = null;
  try { data = await r.json(); } catch (e) { data = null; }
  if (!r.ok) {
    throw new Error((data && data.error) || ('HTTP ' + r.status));
  }
  return data || {};
}

// esc 转义 HTML。所有来自云端的内容都可能是用户自己写的资产文本，
// 直接拼进 innerHTML 会让一个引号把页面结构搞坏。
function esc(v) {
  return String(v == null ? '' : v)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

function row(k, v, cls) {
  return '<div class="row"><span class="k">' + esc(k) + '</span><span class="v ' +
    (cls || '') + '">' + esc(v == null || v === '' ? '—' : v) + '</span></div>';
}

function when(v) {
  if (!v) return '—';
  const d = new Date(v);
  if (isNaN(d.getTime()) || d.getFullYear() < 2000) return '—';
  return d.toLocaleString();
}

function empty(text) {
  return '<div class="empty">' + esc(text) + '</div>';
}

function err(text) {
  return '<div class="err">' + esc(text) + '</div>';
}

// confirmDo 是唯一的高危操作入口。
//
// 每一个会改变云端状态的按钮都必须经过它：二次确认不是可选的装饰，
// 而是需求 14.3 的硬性要求。
function confirmDo(title, body, fn, opts) {
  const o = opts || {};
  $('cfTitle').textContent = title;
  $('cfBody').textContent = body || '';
  $('cfExtra').innerHTML = o.extraHTML || '';
  $('cfError').innerHTML = '';
  const ok = $('cfOK');
  ok.textContent = o.okText || '确认';
  ok.className = 'pri' + (o.danger ? ' hot' : '');
  // 换掉节点而不是改 onclick，避免上一次的处理器残留下来执行了别的事。
  const fresh = ok.cloneNode(true);
  // 上一次成功后按钮停在禁用态，克隆会把它带过来；不复位的话同一页面的第二次确认永远点不了。
  fresh.disabled = false;
  ok.parentNode.replaceChild(fresh, ok);
  fresh.addEventListener('click', async () => {
    fresh.disabled = true;
    $('cfError').innerHTML = '';
    try {
      await fn();
      closeConfirm();
    } catch (e) {
      // 错误单独占一行：失败时不能覆盖输入框，否则用户要点重试就得全部重填。
      $('cfError').innerHTML = err(e.message);
      fresh.disabled = false;
    }
  });
  $('confirmDlg').showModal();
}

function closeConfirm() {
  const d = $('confirmDlg');
  if (d.open) d.close();
}

// banner 显示全局性的状态提示（离线、版本不对齐、维护中）。
function banner(text, bad) {
  const el = $('banner');
  if (!text) { el.innerHTML = ''; return; }
  el.innerHTML = '<div class="banner' + (bad ? ' bad' : '') + '">' + esc(text) + '</div>';
}

// ---------- 导航 ----------

function show(page) {
  document.querySelectorAll('#nav button').forEach((b) => {
    b.classList.toggle('on', b.dataset.page === page);
  });
  document.querySelectorAll('main section').forEach((s) => {
    s.classList.toggle('on', s.id === 'page-' + page);
  });
  if (page === 'overview') loadOverview();
  if (page === 'devices') loadDevices();
  if (page === 'assets') loadBundles();
  if (page === 'secrets') loadSecrets();
  if (page === 'history') loadHistory();
  if (page === 'projects') {
    loadProjects();
    loadSubscriptionDevices();
  }
  if (page === 'tools') loadTools();
  if (page === 'settings') loadSettings();
  if (page === 'device-view') loadDeviceView();
  // 残留提示只在打开概览时扫一次，不随 10 秒轮询（legacy-cleanup 需求 3.4）。
  if (page === 'overview') loadLegacyHint();
}

// ---------- 连接状态 ----------

// conn 是右上角的连接状态。判定只看本机代理给的 /api/status：
// 代理活着才发得出这个页面，所以这个标签唯一要表达的事是“代理能不能连上云端”。
//
// 用 last_sync 的新鲜度而不是 last_error 做主要判据：
// 空闲时长轮询超时也算一轮成功对账，last_sync 会一直前进；
// 而错误一旦被下一轮成功覆盖就会消失，只看它会让断连迟迟不显现。
const SYNC_STALE_MS = 3 * 60 * 1000;

function setConn(text, cls, title) {
  const el = $('conn');
  el.textContent = text;
  el.className = 'tag' + (cls ? ' ' + cls : '');
  el.title = title || text;
}

// syncAge 返回最近一次成功对账距今多久，以及这个时间是否可信。
//
// 刚启动时 last_sync 是 Go 的零值（0001-01-01），它既不是“很久没连上”，
// 也不是有效时间：这一轮对账还没跑完。把它当成过期会让每次重启都先报一次
// 假故障，所以这里显式区分“没有时间”和“时间太旧”。
function syncAge(v) {
  if (!v) return null;
  const t = new Date(v).getTime();
  if (isNaN(t) || new Date(v).getFullYear() < 2000) return null;
  return Date.now() - t;
}

// 阈值取 3 分钟：正常节奏是长轮询 30 秒一轮，退避上限 2 分钟，
// 超过 3 分钟没有任何一轮成功，才是真的连不上。
async function refreshConn() {
  try {
    const r = await fetch('/api/status', { headers: { 'Accept': 'application/json' } });
    const s = await r.json();
    const age = syncAge(s.last_sync);
    if (!s.device_id) {
      setConn('未登记', 'warn', '这台机器还没有登记设备身份');
    } else if (!s.aligned) {
      setConn('需更新', 'bad', '代理 ' + (s.version || '?') +
        ' 与服务端要求的 ' + (s.required || '?') + ' 不一致');
    } else if (s.maintenance) {
      setConn('维护中', 'warn', '服务端正在部署，此时不能写入');
    } else if (s.last_error) {
      setConn('连接异常', 'bad', s.last_error);
    } else if (age === null) {
      setConn('连接中', '', '代理已启动，正在完成第一轮对账');
    } else if (age > SYNC_STALE_MS) {
      setConn('连接异常', 'bad', '已经超过 3 分钟没有成功对账');
    } else {
      setConn('已连接', 'ok', '代理与服务端正常，最近对账 ' + when(s.last_sync));
    }
  } catch (e) {
    // 页面是代理自己发的：取不到 /api/status 说明代理正在重启或已经退出。
    setConn('代理未响应', 'bad', e.message);
  }
}

// ---------- 概览 ----------

async function loadOverview() {
  // 本地状态走代理自己的 /api/status：它不依赖云端，离线时也能看。
  try {
    const r = await fetch('/api/status', { headers: { 'Accept': 'application/json' } });
    const s = await r.json();
    let html = '';
    html += row('服务地址', s.server_url);
    html += row('代理版本', s.version);
    html += row('设备 ID', s.device_id || '未登记');
    html += row('版本对齐', s.aligned ? '已对齐' : '需要更新', s.aligned ? 'ok' : 'bad');
    html += row('维护中', s.maintenance ? '是' : '否', s.maintenance ? 'bad' : 'ok');
    html += row('最近对账', when(s.last_sync));
    html += row('当前 revision', s.revision);
    if (s.last_error) html += row('最近错误', s.last_error, 'bad');
    (s.urls || []).forEach(function (u) {
      const label = u.kind === 'localhost' ? '访问地址（localhost）' : '访问地址（回环）';
      html += row(label, u.available ? u.url : (u.url + '（' + (u.reason || '不可用') + '）'), u.available ? 'ok' : 'bad');
    });
    if (s.log_path) html += row('日志文件', s.log_path);
    $('local').innerHTML = html;
    if (!s.device_id) {
      banner('这台机器还没有登记，先在本机首页完成登记。', true);
    } else if (!s.aligned) {
      banner('代理版本与服务端要求不一致，请先更新到 ' + (s.required || '要求版本') + '。', true);
    } else if (s.maintenance) {
      banner('服务端正在部署，此时不能写入。', false);
    } else {
      banner('');
    }
  } catch (e) {
    $('local').innerHTML = err('读取本机状态失败：' + e.message);
  }

  // 云端状态要看设备身份，离线时读不到是正常的。
  try {
    const st = await api('status');
    let html = '';
    html += row('服务端版本', st.server_version);
    html += row('要求版本', st.required_version);
    html += row('协议版本', st.protocol_version);
    html += row('维护中', st.maintenance ? '是' : '否', st.maintenance ? 'bad' : 'ok');
    html += row('初始化入口', st.bootstrap_open ? '开放（尚未完成初始化）' : '已关闭');
    html += row('恢复模式', st.recovery_mode ? '是' : '否', st.recovery_mode ? 'bad' : 'ok');
    html += row('当前 revision', st.revision);
    html += row('根密钥 ID', st.root_key_id);
    // 冷备校验时间只在初始化、轮换、恢复时更新，服务不持有 Bitwarden 凭据（需求 11.5）。
    html += row('冷备最后校验', when(st.backup_checked_at));
    $('cloud').innerHTML = html;
  } catch (e) {
    $('cloud').innerHTML = err('读取云端状态失败：' + e.message);
  }
}

// ---------- 设备 ----------

async function loadDevices() {
  // 要求版本只在 status 里，设备列表本身不带。取一次给“对齐”列用。
  let required = '';
  try {
    const st = await api('status');
    required = st.required_version || '';
  } catch (e) {
    // 读不到要求版本不影响设备列表本身，对齐列显示成未知即可。
  }

  try {
    const d = await api('devices');
    const list = d.devices || [];
    if (!list.length) {
      $('devices').innerHTML = empty('还没有登记任何设备。');
    } else {
      let html = '<table><thead><tr><th>设备</th><th>类型</th><th>状态</th><th>差异</th>' +
        '<th>版本</th><th>对齐</th><th>最近在线</th><th>证书到期</th><th></th></tr></thead><tbody>';
      for (const x of list) {
        const kind = x.kind === 'mine' ? '我的设备' : '只接收';
        const state = x.revoked ? '<span class="bad">已吊销</span>'
          : (x.online ? '<span class="ok">在线</span>' : '<span class="warn">离线</span>');
        let drift = x.drift > 0 ? '<span class="warn">' + x.drift + ' 条</span>' : '—';
        if (x.too_old > 0) {
          // 代理不认识 ssh/secrets 根：这些条目不会下发，升级代理后自动补上。
          drift += ' <span class="tag bad" title="代理版本过低，不支持凭据落点根">' + x.too_old + ' 条待升级</span>';
        }
        // 未对齐的设备拿不到下发，所以这一列要显眼：它是“为什么这台机器没更新”的答案。
        let align = '—';
        if (x.reported_version && required) {
          align = x.reported_version === required ? '<span class="ok">已对齐</span>'
            : '<span class="bad">需更新</span>';
        }
        let ops = '';
        if (!x.revoked) {
          const next = x.kind === 'mine' ? 'receiver' : 'mine';
          const nextText = next === 'mine' ? '改为我的设备' : '改为只接收';
          ops += '<button class="act" onclick="setKind(&quot;' + esc(x.id) + '&quot;,&quot;' + next +
            '&quot;,&quot;' + esc(x.name || x.id) + '&quot;)">' + nextText + '</button> ';
          ops += '<button class="danger" onclick="revoke(&quot;' + esc(x.id) + '&quot;,&quot;' +
            esc(x.name || x.id) + '&quot;)">吊销</button>';
        } else {
          ops = '<span class="tag">已吊销</span>';
        }
        html += '<tr><td><div>' + esc(x.name || '（未命名）') + '</div><div class="mono">' +
          esc(x.id) + '</div></td><td>' + esc(kind) + '</td><td>' + state + '</td><td>' + drift +
          '</td><td class="mono">' + esc(x.reported_version || '—') + '</td><td>' + align +
          '</td><td>' + esc(when(x.last_seen)) + '</td><td>' + esc(when(x.cert_not_after)) +
          '</td><td>' + ops + '</td></tr>';
      }
      html += '</tbody></table>';
      $('devices').innerHTML = html;
    }
    $('credSlots').innerHTML = credSlotsTable(list);
  } catch (e) {
    $('devices').innerHTML = err('读取设备失败：' + e.message);
  }

  try {
    const r = await api('rotation_list');
    const items = r.items || [];
    if (!items.length) {
      $('rotation').innerHTML = empty('没有待轮换的密钥。');
    } else {
      let html = '<table><thead><tr><th>密钥</th><th>涉及设备</th><th>状态</th></tr></thead><tbody>';
      for (const it of items) {
        html += '<tr><td class="mono">' + esc(it.secret) + '</td><td class="mono">' +
          esc((it.devices || []).join('、')) + '</td><td>' +
          (it.rotated ? '<span class="ok">已轮换 ' + esc(when(it.rotated_at)) + '</span>'
            : '<span class="bad">待轮换</span>') + '</td></tr>';
      }
      html += '</tbody></table>';
      $('rotation').innerHTML = html;
    }
  } catch (e) {
    $('rotation').innerHTML = err('读取轮换清单失败：' + e.message);
  }

  // 覆盖记录：对账时云端发现本地内容被改过，会记在这里（需求 6.2）。
  try {
    const o = await api('overrides');
    const list = o.overrides || [];
    if (!list.length) {
      $('overrides').innerHTML = empty('没有本地改动记录。');
    } else {
      let html = '<table><thead><tr><th>条目</th><th>落点</th><th>发现时间</th></tr></thead><tbody>';
      for (const x of list) {
        // 落点是一组绝对路径，必须一行一个：用顿号连成一串时，
        // 没有断行机会的长路径会把表格撑出卡片外。
        const paths = (x.paths || [])
          .map((p) => '<span class="pathline">' + esc(p) + '</span>').join('');
        html += '<tr><td class="mono">' + esc(x.id) + '</td><td class="mono paths">' +
          paths + '</td><td class="nowrap">' + esc(when(x.detected_at)) + '</td></tr>';
      }
      html += '</tbody></table>';
      $('overrides').innerHTML = html;
    }
  } catch (e) {
    $('overrides').innerHTML = err('读取覆盖记录失败：' + e.message);
  }
}

// credSlotsTable 列出每台设备 ssh、files、secrets 三个根的落点状态（credential-landing 需求 8.2）。
//
// 只有位置与状态，没有内容：服务端本来就不在这里返回内容。
function credSlotsTable(list) {
  const text = { landed: '已落地', drift: '待重发', pending: '未落地', rejected: '被拒', too_old: '代理过旧' };
  const cls = { landed: 'ok', drift: 'warn', pending: 'warn', rejected: 'bad', too_old: 'bad' };
  let rows = '';
  for (const x of list) {
    for (const c of (x.credentials || [])) {
      const paths = (c.paths || []).map((p) => '<span class="pathline">' + esc(p) + '</span>').join('');
      rows += '<tr><td>' + esc(x.name || x.id) + '</td><td>' + esc(c.root) + '</td><td class="mono paths">' +
        (paths || '<span class="mono">' + esc(c.id) + '</span>') + '</td><td><span class="tag ' +
        (cls[c.status] || '') + '">' + esc(text[c.status] || c.status) + '</span></td><td>' +
        esc(c.reason || '') + '</td></tr>';
    }
  }
  if (!rows) return empty('还没有 ssh、files 或 secrets 落点。');
  return '<table><thead><tr><th>设备</th><th>根</th><th>落点</th><th>状态</th><th>原因</th></tr></thead><tbody>' +
    rows + '</tbody></table>';
}

function setKind(id, kind, name) {
  const text = kind === 'mine' ? '我的设备' : '只接收设备';
  confirmDo('修改设备类型', '把「' + name + '」改为' + text + '？', async () => {
    await api('set_device_kind', { device_id: id, kind: kind });
    await loadDevices();
  });
}

function revoke(id, name) {
  // 吊销是不可撤销的，所以确认框里要写清楚收拾残局的办法。
  confirmDo('吊销设备', '吊销「' + name + '」后，这台设备立刻失去访问权，并且不再接收下发。' +
    '它曾经拿到过的密钥会进入轮换清单，需要你自己换新值。这个操作不可撤销。',
    async () => {
      await api('revoke_device', { device_id: id, reason: '在管理面吊销' });
      await loadDevices();
    }, { danger: true, okText: '吊销' });
}

// ---------- 资产 ----------

function bundleScopeLabel(scope) {
  return scope === 'project' ? '项目平面' : scope === 'user' ? '用户平面' : '存量 · 未明确平面';
}

function bundleScopeSelect(id, current) {
  let html = '<label for="' + id + '">分发平面</label><select id="' + id + '">';
  if (!current) html += '<option value="">请选择</option>';
  if (current !== 'project') html += '<option value="project">项目平面（按项目订阅）</option>';
  if (current !== 'user') html += '<option value="user">用户平面（按设备全局订阅）</option>';
  return html + '</select>';
}

function openBundleScope(bundle, current) {
  confirmDo('变更分发平面', '项目与用户平面互斥。先预览受影响的订阅，再决定是否迁移。', async () => {
    const scope = $('cfBundleScope').value;
    if (!scope) throw new Error('请选择目标平面');
    const preview = await api('bundle_scope', { bundle, scope });
    setTimeout(() => confirmBundleScope(preview), 0);
  }, { okText: '预览影响', extraHTML: bundleScopeSelect('cfBundleScope', current) });
}

function confirmBundleScope(p) {
  const nameOf = (t) => [t.name || t.id, t.device, t.path].filter(Boolean).join(' · ');
  const removed = (p.remove || []).map((t) => '<li>' + esc(nameOf(t)) + '</li>').join('');
  const targets = p.targets || [];
  let extra = removed ? '<label>将被退订的旧位置</label><ul>' + removed + '</ul>' : '<p class="sub">没有旧平面订阅需要移除。</p>';
  extra += '<label>新平面的订阅目标（未勾选的不订阅，可稍后再选）</label>';
  for (const [i, t] of targets.entries()) {
    extra += '<div class="row"><label for="cfScopeTarget-' + i + '">' + esc(nameOf(t)) +
      (t.subscribed ? '（已有订阅记录）' : '') + '</label>' +
      '<input type="checkbox" id="cfScopeTarget-' + i + '" style="width:auto"></div>';
  }
  if (!targets.length) extra += '<p class="sub">没有可订阅的目标。</p>';
  confirmDo('确认变更分发平面', p.bundle + '：' + bundleScopeLabel(p.current) + ' → ' + bundleScopeLabel(p.scope) +
    '。其他订阅和本机授权不变；设备在下次同步时清理未改动的旧托管副本。', async () => {
    const selected = targets.filter((_, i) => $('cfScopeTarget-' + i).checked).map((t) => t.id);
    await api('bundle_scope', { bundle: p.bundle, scope: p.scope, base_revision: p.base_revision, targets: selected });
    await loadBundles();
    await openBundle(p.bundle);
  }, { okText: '确认切换', danger: true, extraHTML: extra });
}

async function loadBundles() {
  try {
    const d = await api('list_assets');
    const list = d.bundles || [];
    if (!list.length) {
      $('bundles').innerHTML = empty('还没有任何 bundle。');
      return;
    }
    let html = '<table><thead><tr><th>Bundle</th><th>条目数</th><th>类型</th><th>分发平面</th><th></th></tr></thead><tbody>';
    for (const b of list) {
      html += '<tr><td class="mono">' + esc(b.name) + '</td><td>' + esc(b.items || 0) +
        '</td><td>' + esc((b.kinds || []).join('、')) + '</td><td>' + esc(bundleScopeLabel(b.scope)) + '</td><td>' +
        '<button class="act" onclick="openBundle(&quot;' + esc(b.name) + '&quot;)">浏览</button>' +
        (b.mirror ? ' <span class="tag">第三方 · 只读</span> <button class="act" data-mirror="' + esc(b.name) + '">检查更新</button>' : '') +
        '</td></tr>';
    }
    html += '</tbody></table>';
    $('bundles').innerHTML = html;
    $('bundles').querySelectorAll('[data-mirror]').forEach((button) => {
      button.addEventListener('click', () => {
        const b = list.find((entry) => entry.name === button.dataset.mirror);
        if (!b || !b.mirror) return;
        $('mirrorBundle').value = b.name;
        $('mirrorScope').value = b.scope || '';
        $('mirrorRepo').value = b.mirror.repository;
        $('mirrorDir').value = b.mirror.directory;
        $('mirrorSkills').value = b.mirror.skills.join(', ');
        $('mirrorCommit').value = '';
        $('mirrorPreview').textContent = '当前版本：' + b.mirror.commit + '。点击预览以检查上游。';
        $('mirrorForm').scrollIntoView({ block: 'nearest' });
      });
    });
  } catch (e) {
    $('bundles').innerHTML = err('读取资产列表失败：' + e.message);
  }
}

function mirrorElement(tag, text) {
  const el = document.createElement(tag);
  el.textContent = text;
  return el;
}

async function previewSkillMirror(event) {
  event.preventDefault();
  const button = $('mirrorPreviewButton');
  if (button.disabled) return;
  button.disabled = true;
  const display = $('mirrorPreview');
  display.textContent = '正在读取上游快照…';
  try {
    const p = await api('skill_mirror', {
      bundle: $('mirrorBundle').value.trim(),
      scope: $('mirrorScope').value,
      source: {
        repository: $('mirrorRepo').value.trim(),
        directory: $('mirrorDir').value.trim(),
        skills: $('mirrorSkills').value.split(/[,，]/).map((s) => s.trim()).filter(Boolean),
        commit: $('mirrorCommit').value.trim()
      }
    });
    display.textContent = '';
    display.appendChild(mirrorElement('p', p.bundle + ' · ' + p.source.repository + ' @ ' + p.source.commit));
    display.appendChild(mirrorElement('p', '选择：' + p.source.skills.join('、') + ' · ' + bundleScopeLabel(p.scope)));
    if (p.current) display.appendChild(mirrorElement('p', '当前提交：' + p.current.commit));
    if (!p.changes.length) display.appendChild(mirrorElement('p', '文件内容无变化。'));
    for (const change of p.changes) {
      const detail = document.createElement('details');
      const status = change.before == null ? '新增' : change.after == null ? '删除' : '变更';
      detail.appendChild(mirrorElement('summary', status + ' · ' + change.path));
      for (const [label, value] of [['发布前', change.before], ['发布后', change.after]]) {
        if (value == null) continue;
        detail.appendChild(mirrorElement('p', label));
        const pre = mirrorElement('pre', value);
        pre.style.cssText = 'max-height:16rem;overflow:auto;white-space:pre-wrap;overflow-wrap:anywhere';
        detail.appendChild(pre);
      }
      display.appendChild(detail);
    }
    const publish = mirrorElement('button', '发布预览版本');
    publish.className = 'pri';
    publish.type = 'button';
    publish.style.marginTop = '12px';
    publish.addEventListener('click', () => {
      confirmDo('发布第三方 Skill 镜像', p.bundle + ' 将锁定到 ' + p.source.commit +
        '。' + bundleScopeLabel(p.scope) + '，仅同步给订阅目标，不安装 MCP，也不运行上游脚本。', async () => {
        await api('skill_mirror', { bundle: p.bundle, scope: p.scope, source: p.source, digest: p.digest, base_revision: p.base_revision });
        display.textContent = '已发布 ' + p.bundle + '，可在' + bundleScopeLabel(p.scope) + '的订阅中选择。';
        await loadBundles();
        await openBundle(p.bundle);
      }, { okText: '确认发布' });
    });
    display.appendChild(publish);
  } catch (e) {
    display.innerHTML = err('预览失败：' + e.message);
  } finally {
    button.disabled = false;
  }
}

// openNewBundle 新建一个空 bundle。
//
// 只写一个空 manifest：条目由用户先放文件、再由服务端按文件树推断，
// 也可以直接在编辑框里改 manifest.yaml 显式声明。
function openNewBundle() {
  confirmDo('新建 bundle', 'bundle 名会出现在资产里，也是云端目录名，只能用字母、数字和连字符。',
    async () => {
      const name = ($('cfName').value || '').trim();
      if (!name) throw new Error('名称不能为空');
      const scope = $('cfNewScope').value;
      if (!scope) throw new Error('请选择分发平面');
      await api('write_asset', {
        bundle: name, scope,
        items: [],
        manifest: encode('name: ' + name + '\nitems: []\n'),
        message: '新建 bundle ' + name
      });
      await loadBundles();
      await openBundle(name);
    }, {
      okText: '创建',
      extraHTML: '<label for="cfName">bundle 名</label>' +
        '<input id="cfName" placeholder="例如 woa">' + bundleScopeSelect('cfNewScope', '')
    });
}

async function openBundle(name) {
  try {
    const a = await api('read_asset', { bundle: name });
    currentBundle = name;
    currentAsset = a;
    $('assetDetailCard').style.display = 'block';
    $('assetTitle').textContent = name + '（revision ' + (a.revision || '—') + '）';

    let html = '';
    if ((a.items || []).length) {
      html += '<table><thead><tr><th>条目</th><th>类型</th><th>说明</th><th>路径</th><th>平面</th><th>落点</th></tr></thead><tbody>';
      for (const it of a.items) {
        html += '<tr><td class="mono">' + esc(it.name) + '</td><td>' + esc(it.kind) +
          '</td><td>' + esc(it.description || '—') +
          '</td><td class="mono">' + esc(it.path) + '</td><td>' +
          esc((it.planes || []).join('、')) + '</td><td>' + fileSlotCell(it, a.files || []) + '</td></tr>';
      }
      html += '</tbody></table>';
    }
    if (a.mirror) {
      html = row('第三方来源（只读）', a.mirror.repository + ' @ ' + a.mirror.commit, 'mono') + html;
    }
    $('assetDetail').innerHTML = row('分发平面', bundleScopeLabel(a.scope)) + html +
      '<div class="toolbar"><button class="act" id="changeBundleScope">变更分发平面</button></div>';
    $('changeBundleScope').onclick = () => openBundleScope(name, a.scope);
    $('assetContent').readOnly = !!a.mirror;
    $('assetEditor').querySelectorAll('.mirror-hide').forEach((el) => { el.hidden = !!a.mirror; });

    // 文件下拉里只放真实文件，manifest.yaml 单独作为一项，方便直接改声明。
    const sel = $('assetFile');
    sel.innerHTML = '';
    for (const f of (a.files || [])) {
      const o = document.createElement('option');
      o.value = f.path;
      o.textContent = f.path;
      sel.appendChild(o);
    }
    if (a.manifest) {
      const o = document.createElement('option');
      o.value = 'manifest.yaml';
      o.textContent = 'manifest.yaml（声明）';
      sel.appendChild(o);
    }
    $('assetEditor').style.display = 'block';
    showAssetFile();
  } catch (e) {
    $('assetDetailCard').style.display = 'block';
    $('assetTitle').textContent = name;
    $('assetDetail').innerHTML = err('读取内容失败：' + e.message);
    $('assetEditor').style.display = 'none';
  }
}

// fileSlotCell 给 file 条目显示落点、格式与是否含密钥（credential-landing 需求 8.1）。
//
// 是否含密钥按与服务端相同的口径判断：内容引用了密钥，或者是 ssh 根下的私钥。
function fileSlotCell(it, files) {
  if (it.kind !== 'file') return '—';
  const base = it.root === 'ssh' ? '~/.ssh/' : '<项目>/.secrets/';
  const f = files.find((x) => x.path === it.path);
  const body = f ? decode(f.content) : '';
  const privKey = it.root === 'ssh' && /^dec_[^/]+$/.test(it.target || '') && !/\.pub$/.test(it.target || '');
  let html = '<span class="mono">' + esc(base + (it.target || '')) + '</span>';
  if (it.format === 'managed_block') html += ' <span class="tag">托管块</span>';
  if (privKey || body.indexOf('{{secret:') >= 0) html += ' <span class="tag warn">含密钥</span>';
  return html;
}

// addFileItem 在当前 bundle 里新增一条受控文件（ssh、files 或 secrets 根）。
//
// 含密钥的文件只写密钥占位符，明文放在密钥页：资产文件里出现私钥会被服务端拒绝。
function addFileItem() {
  if (!currentAsset || !currentBundle) return;
  confirmDo('新增受控文件', 'ssh 根落在 ~/.ssh（私钥用 dec_ 开头，config 只写托管块）；' +
    'files 根落在 ~/.dec/files；' +
    'secrets 根落在每个订阅项目的 .secrets 目录。写入会立刻下发。', async () => {
    const root = $('fiRoot').value;
    const target = ($('fiTarget').value || '').trim();
    const secret = ($('fiSecret').value || '').trim();
    const content = $('fiContent').value || '';
    if (!target) throw new Error('目标路径不能为空');
    if (!secret && !content) throw new Error('需要填密钥名或内容');
    const name = (root + '-' + target).toLowerCase().replace(/[^a-z0-9._-]+/g, '-').slice(0, 64);
    const path = 'files/' + root + '/' + target;
    if ((currentAsset.files || []).some((f) => f.path === path)) throw new Error('这个落点已经存在');
    let manifest = decode(currentAsset.manifest) || ('name: ' + currentBundle + '\nitems: []\n');
    manifest = manifest.replace(/^items:\s*\[\]\s*$/m, 'items:');
    if (!/\n$/.test(manifest)) manifest += '\n';
    const plane = root === 'secrets' ? 'project' : 'user';
    manifest += '  - kind: file\n    path: ' + path + '\n    name: ' + name +
      '\n    planes: [' + plane + ']\n    root: ' + root +
      '\n    target: ' + target + '\n' +
      (root === 'ssh' && target === 'config' ? '    format: managed_block\n' : '');
    const files = (currentAsset.files || []).map((f) => ({ path: f.path, content: f.content, executable: !!f.executable }));
    files.push({ path: path, content: encode(secret ? '{{secret:' + secret + '}}' : content) });
    await api('write_asset', {
      bundle: currentBundle,
      items: files,
      manifest: encode(manifest),
      message: '管理面新增受控文件 ' + root + '/' + target
    });
    await openBundle(currentBundle);
    await loadBundles();
  }, {
    okText: '写入并下发',
    extraHTML: '<label for="fiRoot">落点根</label><select id="fiRoot"><option value="ssh">ssh（~/.ssh）</option>' +
      '<option value="files">files（~/.dec/files）</option>' +
      '<option value="secrets">secrets（项目 .secrets）</option></select>' +
      '<label for="fiTarget">目标路径</label><input id="fiTarget" placeholder="例如 dec_github、config.d/dec.conf、relkit/token.json">' +
      '<label for="fiSecret">密钥名（含密钥时填，内容留空）</label><input id="fiSecret" placeholder="例如 ssh-dec-github">' +
      '<label for="fiContent">内容（不含密钥时填）</label><textarea id="fiContent"></textarea>'
  });
}

// showAssetFile 把选中的文件内容填进编辑框。
function showAssetFile() {
  if (!currentAsset) return;
  const path = $('assetFile').value;
  if (path === 'manifest.yaml') {
    // 响应里 manifest 是 []byte，序列化后是 base64，这里要解码成文本给人编辑。
    $('assetContent').value = decode(currentAsset.manifest);
    return;
  }
  const f = (currentAsset.files || []).find((x) => x.path === path);
  $('assetContent').value = f ? decode(f.content) : '';
}

// decode 把 base64 内容还原成文本。
//
// 协议里文件内容是 []byte，Go 会按 base64 编码成 JSON 字符串。
// 资产都是文本（markdown、json），按 UTF-8 解码是安全的。
function decode(b64) {
  if (!b64) return '';
  try {
    const bin = atob(b64);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    return new TextDecoder('utf-8').decode(bytes);
  } catch (e) {
    return '';
  }
}

// encode 把文本编成 base64，与服务端的 []byte 对齐。
function encode(text) {
  const bytes = new TextEncoder().encode(text || '');
  let bin = '';
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin);
}

// addAssetFile 给当前 bundle 增加一个文件。
//
// 只在前端把新路径塞进下拉并切换过去，真正落盘要等“保存并下发”：
// 提前写入会让一个半成品文件立刻下发到所有订阅设备。
function addAssetFile() {
  confirmDo('新增文件', '新增的文件在点“保存并下发”之前不会写到云端。' +
    '如果是 skill，放一个 demo/SKILL.md 就会让服务端把 demo 识别成 skill 条目。', async () => {
    const p = ($('newFilePath').value || '').trim();
    if (!p) throw new Error('路径不能为空');
    if ((currentAsset.files || []).some((f) => f.path === p)) throw new Error('这个路径已经存在');
    const sel = $('assetFile');
    const o = document.createElement('option');
    o.value = p;
    o.textContent = p + '（新）';
    sel.appendChild(o);
    sel.value = p;
    $('assetContent').value = '';
    closeConfirm();
  }, {
    okText: '添加',
    extraHTML: '<label for="newFilePath">文件路径</label>' +
      '<input id="newFilePath" placeholder="例如 demo/SKILL.md">'
  });
}

// saveAssetFile 把整包写回。
//
// 写入是整体替换语义，所以哪怕只改了一个文件，也要把所有文件一起提交：
// 漏掉的文件会被当成已删除。
function saveAssetFile() {
  if (!currentAsset || !currentBundle) return;
  const path = $('assetFile').value;
  const text = $('assetContent').value;
  const msg = ($('assetMessage').value || '').trim();

  const files = [];
  for (const f of (currentAsset.files || [])) {
    files.push({
      path: f.path,
      content: f.path === path ? encode(text) : f.content,
      executable: !!f.executable
    });
  }
  // 原来没有这个文件，说明是新增：把编辑框里的内容补进去。
  if (!files.some((f) => f.path === path) && path !== 'manifest.yaml') {
    files.push({ path: path, content: encode(text) });
  }

  // manifest 原样写回：响应里它就是 base64 的原文，只有用户真的改了才重新编码。
  // 不原样带回去，服务端会按文件树重新推断，planes 与 host 这些声明会被悄悄改掉。
  let manifestRaw = currentAsset.manifest || '';
  if (path === 'manifest.yaml') {
    manifestRaw = text ? encode(text) : '';
  }

  confirmDo('写入资产', '把 ' + currentBundle + ' / ' + path + ' 的内容写回云端？' +
    '写入会立刻下发到订阅了它的设备，并留下一条可回滚的提交。', async () => {
    await api('write_asset', {
      bundle: currentBundle,
      items: files,
      manifest: manifestRaw || null,
      message: msg || ('管理面修改 ' + path)
    });
    $('assetMessage').value = '';
    await openBundle(currentBundle);
    await loadBundles();
  }, { okText: '写入并下发' });
}

function cancelAssetEdit() {
  $('assetEditor').style.display = 'none';
  $('assetDetailCard').style.display = 'none';
  currentAsset = null;
  currentBundle = null;
}

// ---------- 密钥 ----------

async function loadSecrets() {
  try {
    const d = await api('list_secrets');
    const list = d.secrets || [];
    if (!list.length) {
      $('secrets').innerHTML = empty('还没有任何密钥。');
      return;
    }
    let html = '<table><thead><tr><th>名称</th><th>说明</th><th>引用</th><th>更新</th><th></th></tr></thead><tbody>';
    for (const s of list) {
      const refs = (s.refs || []).map((r) => r.bundle + '/' + r.item).join('、');
      html += '<tr><td class="mono">' + esc(s.name) + '</td><td>' + esc(s.notes || '—') +
        '</td><td class="mono">' + esc(refs || '—') + '</td><td>' + esc(when(s.updated_at)) +
        '</td><td><button class="act" onclick="revealSecret(&quot;' + esc(s.name) +
        '&quot;)">查看</button> <button class="act" onclick="editSecret(&quot;' + esc(s.name) +
        '&quot;,&quot;' + esc(s.notes || '') + '&quot;)">改值</button> ' +
        '<button class="danger" onclick="removeSecret(&quot;' + esc(s.name) +
        '&quot;)">删除</button></td></tr>';
    }
    html += '</tbody></table>';
    $('secrets').innerHTML = html;
  } catch (e) {
    $('secrets').innerHTML = err('读取密钥失败：' + e.message);
  }
}

// revealSecret 显式查看明文。
//
// 必须填理由：这条路径会记进审计，理由就是事后唯一能解释“为什么看”的东西。
// 明文不写回列表——列表可能被截图或被投屏——而是单独出现，并带一个显眼的关闭入口。
function revealSecret(name) {
  confirmDo('查看密钥明文', '读取 ' + name + ' 的明文会记入审计日志。', async () => {
    const reason = ($('cfReason').value || '').trim();
    if (!reason) throw new Error('必须填写查看理由');
    const r = await api('read_secret', { name: name, reason: reason });
    showPlaintext(name, r.value, reason);
    closeConfirm();
  }, {
    okText: '查看',
    extraHTML: '<label for="cfReason">查看理由（记入审计）</label>' +
      '<input id="cfReason" placeholder="例如：需要核对上游服务是否被改过">'
  });
}

// showPlaintext 把明文放进一个临时卡片，并允许手动收起。
function showPlaintext(name, value, reason) {
  const old = $('plainCard');
  if (old) old.remove();
  const card = document.createElement('div');
  card.className = 'card';
  card.id = 'plainCard';
  card.innerHTML = '<h3>' + esc(name) + ' 的明文</h3>' +
    '<div class="row"><span class="k">值</span><span class="v">' + esc(value) + '</span></div>' +
    '<div class="row"><span class="k">理由</span><span class="v">' + esc(reason) + '</span></div>' +
    '<div class="toolbar" style="margin-top:12px">' +
    '<button class="act" onclick="document.getElementById(&quot;plainCard&quot;).remove()">收起</button>' +
    '</div>';
  $('page-secrets').appendChild(card);
}

function editSecret(name, notes) {
  confirmDo('修改密钥', '为 ' + name + ' 写入新值。写入后订阅设备会立刻收到新内容。', async () => {
    const value = $('cfValue').value;
    if (!value) throw new Error('新值不能为空');
    await api('put_secret', {
      name: name,
      value: value,
      notes: notes,
      message: ($('cfMsg').value || '').trim()
    });
    await loadSecrets();
  }, {
    okText: '写入并下发',
    extraHTML: '<label for="cfValue">新值</label><textarea id="cfValue"></textarea>' +
      '<label for="cfMsg">提交说明</label><input id="cfMsg" placeholder="例如：上游轮换了 token">'
  });
}

function openSecretForm() {
  confirmDo('新增密钥', '明文只存在于这一次请求里，写入后立刻加密。', async () => {
    const name = ($('cfName').value || '').trim();
    const value = $('cfValue').value;
    if (!name) throw new Error('名称不能为空');
    if (!value) throw new Error('值不能为空');
    await api('put_secret', {
      name: name,
      value: value,
      notes: ($('cfNotes').value || '').trim()
    });
    await loadSecrets();
  }, {
    okText: '写入',
    extraHTML: '<label for="cfName">名称</label><input id="cfName" placeholder="例如 github-token">' +
      '<label for="cfValue">值</label><textarea id="cfValue"></textarea>' +
      '<label for="cfNotes">说明（给人看，不含明文）</label><input id="cfNotes">'
  });
}

function removeSecret(name) {
  confirmDo('删除密钥', '删除 ' + name + '。如果还有资产引用它，删除会被拒绝，需要先改资产。',
    async () => {
      await api('delete_secret', { name: name, message: '管理面删除' });
      await loadSecrets();
    }, { danger: true, okText: '删除' });
}

// ---------- 历史 ----------

async function loadHistory() {
  const kind = $('histKind').value;
  const id = $('histID').value.trim();
  if (!id) {
    $('history').innerHTML = empty('填入 bundle 名或密钥名后显示历史。');
    return;
  }
  try {
    const d = await api('history', { kind: kind, id: id, limit: 50 });
    const list = d.entries || [];
    // 本机只保留一段历史（ADR 0061），说清楚更早的在哪，免得以为数据丢了。
    let note = '';
    if (d.retention_days) {
      note = '<p class="sub">本机保留最近 ' + d.retention_days + ' 天的历史' +
        (d.truncated ? '（起点 ' + esc(when(d.retained_since)) + '）；更早的版本在冷备仓库 dec-cloud-backup 中完整保存。' : '。') + '</p>';
    }
    if (!list.length) {
      $('history').innerHTML = note + empty('没有历史记录。');
      return;
    }
    let html = note + '<table><thead><tr><th>时间</th><th>提交</th><th>说明</th><th>来源</th><th></th></tr></thead><tbody>';
    for (const e of list) {
      html += '<tr><td>' + esc(when(e.created_at)) + '</td><td class="mono">' +
        esc((e.commit || '').slice(0, 8)) + '</td><td>' + esc(e.message) +
        (e.baseline ? ' <span class="sub">（保留期起点快照）</span>' : '') + '</td><td>' +
        esc(e.source || e.author) + '</td><td><button class="act" onclick="rollback(&quot;' +
        esc(e.commit) + '&quot;,&quot;' + esc(e.message || '') + '&quot;)">回滚到此</button>' +
        '</td></tr>';
    }
    html += '</tbody></table>';
    $('history').innerHTML = html;
  } catch (e) {
    $('history').innerHTML = err('读取历史失败：' + e.message);
  }
}

function rollback(commit, message) {
  const kind = $('histKind').value;
  const id = $('histID').value.trim();
  // 回滚不是删历史：它把目标内容写成一条新提交，所以回滚本身也能再被回滚。
  // 这句话必须出现在确认框里，否则用户会以为自己在销毁数据。
  confirmDo('回滚', '把 ' + kind + '「' + id + '」回滚到提交 ' + commit.slice(0, 8) +
    '（' + message + '）。回滚会以一条新提交写回目标内容，不会改写历史，' +
    '因此这次回滚本身也可以再被回滚。执行后立刻下发。', async () => {
    await api('rollback', { kind: kind, id: id, commit: commit, message: '管理面回滚' });
    await loadHistory();
  }, { danger: true, okText: '回滚' });
}

// ---------- 项目 ----------

async function readProjectJSON(path) {
  const r = await fetch(path, { cache: 'no-store', headers: { 'Accept': 'application/json' } });
  if (!r.ok) throw new Error('HTTP ' + r.status);
  return r.json();
}

let projectLoad = 0;

async function loadProjects() {
  const load = ++projectLoad;
  const [l, c, s] = await Promise.allSettled([
    readProjectJSON('/api/projects'), api('projects'), readProjectJSON('/api/status')
  ]);
  if (load !== projectLoad) return;
  const errors = [[l, '本机授权'], [c, '云端项目'], [s, '本机设备身份']].map(([r, label]) =>
    r.status === 'rejected' ? err('读取' + label + '失败：' + r.reason.message) : '').join('');
  renderProjectCards(l.status === 'fulfilled' ? l.value.projects || [] : null,
    c.status === 'fulfilled' ? c.value.projects || [] : null,
    s.status === 'fulfilled' ? s.value.device_id || '' : '', errors);
}

// 两端已经清理过路径，只在显示时统一 Windows 盘符路径的斜杠和大小写。
// 这不是授权校验，写入范围仍由本机代理决定。
function projectPathKey(path) {
  return /^[a-z]:[\\/]/i.test(path) ? path.replace(/\\/g, '/').toLowerCase() : path;
}

function renderProjectCards(local, cloud, deviceID, errors) {
  const remaining = new Map((local || []).map((p) => [p.ID, p]));
  const cards = [];
  for (const p of cloud || []) {
    if (!deviceID || p.device_id !== deviceID) continue;
    cards.push([p, remaining.get(p.id)]);
    remaining.delete(p.id);
  }
  for (const p of remaining.values()) cards.push([null, p]);
  for (const p of cloud || []) {
    if (!deviceID || p.device_id !== deviceID) cards.push([p, null]);
  }

  const actions = [];
  const button = (label, cls, act) => '<button type="button" class="' + cls +
    '" data-project-action="' + (actions.push(act) - 1) + '">' + label + '</button>';
  let html = errors;
  for (const [p, m] of cards) {
    const samePath = m && (!p || projectPathKey(m.Path) === projectPathKey(p.path));
    let status, tone = '', hint = '', buttons = [];
    if (p && !deviceID) {
      status = '本机设备身份未确认';
    } else if (p && p.device_id !== deviceID) {
      status = '到目标设备查看或授权';
    } else if (local === null) {
      status = '无法读取本机授权';
    } else if (!m) {
      status = '待本机授权';
      tone = 'warn';
      hint = '授权前不会向此目录同步项目资产。';
      buttons.push(button('授权本机目录', 'pri', () => addLocalProject({ id: p.id, path: p.path })));
    } else if (!samePath) {
      status = '本机授权路径不一致';
      tone = 'warn';
      hint = '原授权不能用于云端新路径。请核对两个目录，撤销旧授权后再确认新路径。';
    } else {
      status = m.AllowExternalDocuments ? '已授权 · Skill / Rule' :
        m.AllowExternalSkills ? '已授权 · 仅 Skill' : '本机已授权';
      tone = 'ok';
    }
    if (p) buttons.push(button('调整订阅', 'act', () => editProjectSubscriptions(p)));
    if (m) buttons.push(button('撤销本机授权', 'danger', () => removeLocalProject(m)));
    if (p) buttons.push(button('删除云端项目', 'danger', () => removeCloudProject(p.id, p.name || p.id)));

    const id = p ? p.id : m.ID;
    const path = samePath ? m.Path : p.path;
    const device = !p || p.device_id === deviceID ? '本机' + (p && p.device_name ? ' · ' + p.device_name : '') :
      (p.device_name || p.device_id);
    const bundles = p ? (p.bundles || []).join('、') || '未订阅' :
      (cloud === null ? '暂不可读' : deviceID ? '无云端项目登记' : '无法核对所属设备');
    html += '<article class="card project-card"><div class="project-head">' +
      '<h3 class="project-title">' + esc(p && p.name || id) + '</h3>' +
      '<span class="tag ' + tone + '">' + esc(status) + '</span></div>' +
      '<div class="mono project-meta">' + esc(device) + ' · ' + esc(id) + '</div>' +
      '<div class="project-details">' + row('项目目录', path) +
      (m && !samePath ? row('已授权的本机目录', m.Path) : '') + row('云端订阅', bundles) + '</div>' +
      (hint ? '<p class="sub project-hint">' + esc(hint) + '</p>' : '') +
      '<div class="toolbar">' + buttons.join('') + '</div></article>';
  }
  const box = $('projectCards');
  box.innerHTML = html || empty('还没有项目。');
  box.querySelectorAll('[data-project-action]').forEach((b) => {
    b.addEventListener('click', actions[Number(b.dataset.projectAction)]);
  });
}

// loadSubscriptionDevices 填设备下拉，并显示选中设备的订阅。
async function loadSubscriptionDevices() {
  try {
    const [d, s] = await Promise.all([api('devices'), readProjectJSON('/api/status').catch(() => ({}))]);
    const list = (d.devices || []).filter((x) => !x.revoked);
    const localID = (s && s.device_id) || '';
    const sel = $('subDevice');
    const keep = sel.value;
    sel.innerHTML = '';
    for (const x of list) {
      const o = document.createElement('option');
      o.value = x.id;
      o.textContent = (x.name || '（未命名）') + ' · ' + x.id + (localID && x.id === localID ? '（本机）' : '');
      sel.appendChild(o);
    }
    if (keep && list.some((x) => x.id === keep)) sel.value = keep;
    else if (localID && list.some((x) => x.id === localID)) sel.value = localID;
    if (list.length) await loadSubscriptions();
    else $('subscriptions').innerHTML = empty('没有可用设备。');
  } catch (e) {
    $('subscriptions').innerHTML = err('读取设备失败：' + e.message);
  }
}

// loadSubscriptions 显示选中设备已订阅的 bundle，并允许调整。
async function loadSubscriptions() {
  const deviceID = $('subDevice').value;
  if (!deviceID) {
    $('subscriptions').innerHTML = empty('先选一台设备。');
    return;
  }
  try {
    const [dv, ab] = await Promise.all([api('devices'), api('list_assets')]);
    const dev = (dv.devices || []).find((x) => x.id === deviceID);
    if (!dev) {
      $('subscriptions').innerHTML = empty('设备已不存在。');
      return;
    }
    const has = new Set(dev.user_bundles || []);
    const all = (ab.bundles || []).filter((b) => b.scope === 'user' || has.has(b.name));
    for (const name of has) {
      if (!all.some((b) => b.name === name)) all.push({ name });
    }
    if (!all.length) {
      $('subscriptions').innerHTML = empty('还没有 bundle 可以订阅。');
      return;
    }
    let html = '<table><thead><tr><th>Bundle</th><th>条目数</th><th>订阅</th></tr></thead><tbody>';
    for (const b of all) {
      const on = has.has(b.name);
      html += '<tr><td class="mono">' + esc(b.name) + '</td><td>' + esc(b.items || 0) +
        '</td><td>' + (on ? '<span class="ok">已订阅</span>' : '<span class="tag">未订阅</span>') +
        '</td></tr>';
    }
    html += '</tbody></table>';
    $('subscriptions').innerHTML = html;
    window.subDevice = deviceID;
    window.subAll = all.map((b) => b.name);
    window.subHas = Array.from(has);
    $('subscriptions').insertAdjacentHTML('beforeend',
      '<div class="toolbar" style="margin-top:12px">' +
      '<button class="pri" onclick="editSubscriptions()">调整订阅</button></div>');
  } catch (e) {
    $('subscriptions').innerHTML = err('读取订阅失败：' + e.message);
  }
}

function editSubscriptions() {
  const deviceID = window.subDevice;
  const all = window.subAll || [];
  const has = new Set(window.subHas || []);
  if (!deviceID || !all.length) return;
  let extra = '<label>勾选这台设备要接收的 bundle</label>';
  for (const name of all) {
    extra += '<div class="row"><span class="k mono">' + esc(name) + '</span>' +
      '<input type="checkbox" id="sub-' + esc(name) + '"' + (has.has(name) ? ' checked' : '') +
      ' style="width:auto"></div>';
  }
  confirmDo('调整订阅', '取消订阅会把这台设备上对应的落点删掉。', async () => {
    const picked = all.filter((n) => $('sub-' + n).checked);
    await api('set_subscriptions', { device_id: deviceID, bundles: picked });
    await loadSubscriptions();
  }, { okText: '保存', extraHTML: extra });
}

function editProjectSubscriptions(p) {
  confirmDo('调整项目订阅', '只影响 ' + p.name + ' 的项目落点。这里只能新增项目平面订阅。', async () => {
    const bundles = readProjectBundleChoices();
    await api('put_project', { id: p.id, device_id: p.device_id, name: p.name, path: p.path, bundles: bundles });
    await loadProjects();
  }, {
    okText: '保存',
    extraHTML: '<label>项目订阅</label><div id="cfProjectBundles"></div>'
  });
  fillProjectBundleChoices($('cfProjectBundles'), p.bundles || []);
}

async function fillProjectBundleChoices(el, current) {
  el.textContent = '正在读取项目平面 bundle…';
  try {
    const assets = await api('list_assets');
    if (!el.isConnected) return;
    const all = (assets.bundles || []).filter((b) => b.scope === 'project').map((b) => b.name);
    const choices = [...new Set([...all, ...current])];
    el.innerHTML = choices.map((name, i) => '<div class="row"><label for="cfProjectBundle-' + i + '">' + esc(name) +
      '</label><input id="cfProjectBundle-' + i + '" type="checkbox" name="project-bundle" value="' + esc(name) + '"' +
      (current.includes(name) ? ' checked' : '') + ' style="width:auto"></div>').join('') || empty('暂无项目平面 bundle。');
    el.dataset.ready = '1';
  } catch (e) {
    if (el.isConnected) el.innerHTML = err('读取 bundle 失败：' + e.message);
  }
}

function readProjectBundleChoices() {
  const el = $('cfProjectBundles');
  if (el.dataset.ready !== '1') throw new Error('项目 bundle 列表尚未读取成功');
  return Array.from(el.querySelectorAll('input:checked'), (input) => input.value);
}

function addLocalProject(registration) {
  const id = registration.id;
  const path = registration.path;
  confirmDo('授权本机目录', '请核对项目 ID 与这台机器上的实际目录。' +
    '如果目录在主目录外，必须手动选择允许同步的文档范围。云端订阅不会改变。', async () => {
    const scope = $('cfExternalScope').value;
    if ($('cfExternalScopeWrap').dataset.outsideHome === '1' && !scope) {
      $('cfExternalScope').focus();
      throw new Error('该目录位于用户主目录外，请先在上方选择允许同步的文档范围。');
    }
    const current = (await readProjectJSON('/api/projects')).projects || [];
    if (current.some((p) => p.ID === id)) {
      throw new Error('该项目已在本机登记。不会覆盖现有授权，请关闭弹窗并核对项目卡片。');
    }
    await postJSON('/api/projects', current.concat([{ ID: id, Path: path,
      AllowExternalSkills: scope === 'skills', AllowExternalDocuments: scope === 'documents' }]));
    const link = new URLSearchParams(location.hash.slice(1));
    if (link.get('project_id') === id && projectPathKey(link.get('project_path') || '') === projectPathKey(path)) {
      $('reviewLocalProject').hidden = true;
      history.replaceState(null, '', location.pathname + location.search);
    }
    await loadProjects();
  }, {
    okText: '确认授权',
    extraHTML: '<label for="cfID">项目 ID</label><input id="cfID" readonly>' +
      '<label for="cfPath">本机绝对路径</label><input id="cfPath" readonly>' +
      '<div id="cfPathNote" class="sub" style="margin:8px 0 0">正在检查目录位置…</div>' +
      '<div id="cfExternalScopeWrap" hidden><label for="cfExternalScope">主目录外的授权范围</label>' +
      '<select id="cfExternalScope"><option value="">请选择允许同步的文档范围…</option>' +
      '<option value="skills">仅 Skill 文档</option>' +
      '<option value="documents">Skill 和 Rule 文档</option></select></div>'
  });
  $('cfID').value = id;
  $('cfPath').value = path;
  inspectLocalProjectPath(path, $('cfPathNote'), $('cfExternalScopeWrap'), $('cfExternalScope'), $('cfOK'));
}

async function inspectLocalProjectPath(path, note, wrap, sel, okBtn) {
  const syncOK = () => {
    okBtn.disabled = wrap.dataset.outsideHome === '1' && !sel.value;
  };
  sel.addEventListener('change', () => {
    $('cfError').innerHTML = '';
    syncOK();
  });
  try {
    const res = await postJSON('/api/projects/check', { path: path });
    if (!wrap.isConnected) return;
    if (res.outside_home) {
      wrap.hidden = false;
      wrap.dataset.outsideHome = '1';
      sel.options[0].textContent = '请选择允许同步的文档范围…';
      note.className = 'sub warn';
      note.textContent = '该目录位于用户主目录外，请手动选择允许同步的文档范围。' +
        '外部目录仅支持不含密钥的 Skill / Rule 文档（不支持脚本、凭据、环境变量或 MCP）。';
      syncOK();
      if (!res.valid && res.error) $('cfError').innerHTML = err(res.error);
    } else {
      wrap.hidden = true;
      wrap.dataset.outsideHome = '0';
      sel.value = '';
      note.className = 'sub';
      note.textContent = res.valid ? '该目录位于当前用户主目录内，可直接授权。' : '';
      okBtn.disabled = false;
      if (!res.valid && res.error) $('cfError').innerHTML = err(res.error);
    }
  } catch (e) {
    if (!wrap.isConnected) return;
    wrap.hidden = false;
    wrap.dataset.outsideHome = '';
    sel.options[0].textContent = '仅主目录内（不授权主目录外）';
    note.className = 'sub';
    note.textContent = '未能预检目录位置：如果目录在用户主目录外，请手动选择允许同步的文档范围。';
    okBtn.disabled = false;
  }
}

// addCloudProject 只保存云端配置。本机授权由目标设备上的项目卡片单独发起。
function addCloudProject() {
  confirmDo('新增项目', '这一步只保存云端项目和订阅，不会授权任何目录。保存后，' +
    '请在项目所在设备的卡片上点「授权本机目录」。', async () => {
    const name = ($('cfName').value || '').trim();
    const path = ($('cfPath').value || '').trim();
    const bundles = readProjectBundleChoices();
    if (!name || !path) throw new Error('名称与路径都必须填');
    const deviceID = $('cfDevice').value;
    if (!deviceID) throw new Error('请选择所属设备');
    await api('put_project', {
      device_id: deviceID, name: name, path: path, bundles: bundles
    });
    await loadProjects();
  }, {
    okText: '保存云端配置',
    extraHTML: '<label for="cfName">项目名</label><input id="cfName" placeholder="例如 dec">' +
      '<label for="cfPath">目标设备上的绝对路径</label><input id="cfPath" placeholder="例如 D:/workspace/Dec">' +
      '<label>项目订阅</label><div id="cfProjectBundles"></div>' +
      '<label for="cfDevice">所属设备</label>' +
      '<select id="cfDevice"><option value="">正在读取设备…</option></select>'
  });
  fillProjectDeviceSelect($('cfDevice'));
  fillProjectBundleChoices($('cfProjectBundles'), []);
}

async function fillProjectDeviceSelect(sel) {
  try {
    const [d, s] = await Promise.all([api('devices'), readProjectJSON('/api/status').catch(() => ({}))]);
    const devices = (d.devices || []).filter((x) => !x.revoked);
    sel.options[0].textContent = devices.length ? '请选择设备' : '没有可用设备';
    for (const x of devices) {
      const o = document.createElement('option');
      o.value = x.id;
      o.textContent = (x.name || '（未命名）') + ' · ' + x.id + (x.id === s.device_id ? '（本机）' : '');
      sel.appendChild(o);
    }
    if (devices.some((x) => x.id === s.device_id)) sel.value = s.device_id;
  } catch (e) {
    sel.options[0].textContent = '读取设备失败：' + e.message;
  }
}

function removeLocalProject(p) {
  confirmDo('撤销本机授权', '撤销「' + p.Path + '」的本机授权后，云端订阅不变，已落地文件保留。' +
    '如需清理托管文件，请先取消订阅并等待同步完成。', async () => {
    const current = (await readProjectJSON('/api/projects')).projects || [];
    const match = current.find((x) => x.ID === p.ID);
    if (!match || match.Path !== p.Path || match.AllowExternalSkills !== p.AllowExternalSkills ||
        match.AllowExternalDocuments !== p.AllowExternalDocuments) {
      throw new Error('本机授权已变化，请关闭弹窗并重新查看项目卡片。');
    }
    await postJSON('/api/projects', current.filter((x) => x.ID !== p.ID));
    await loadProjects();
  }, { danger: true, okText: '撤销授权' });
}

function removeCloudProject(id, name) {
  confirmDo('删除云端项目', '删除云端项目「' + name + '」及其订阅，不会撤销本机授权。' +
    '若本机授权仍有效，已托管的项目文档将随同步清理。', async () => {
    await api('delete_project', { id: id });
    await loadProjects();
  }, { danger: true, okText: '删除' });
}

async function postJSON(path, body) {
  const r = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {})
  });
  let data = {};
  try { data = await r.json(); } catch (e) {}
  if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
  return data;
}

// postProgress 发一个会持续回传进度的请求，逐帧交给 onProgress。
//
// 用 fetch 读 SSE 而不是 EventSource：执行会删文件，必须是 POST + JSON 体，
// EventSource 只能发 GET。这里手工拆流，只认 data: 行。
//
// 返回 result 事件的负载，即最终执行结果。
async function postProgress(path, body, onProgress) {
  const r = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {})
  });
  if (!r.ok) {
    let msg = 'HTTP ' + r.status;
    try { msg = (await r.json()).error || msg; } catch (e) {}
    throw new Error(msg);
  }
  const reader = r.body.getReader();
  const dec = new TextDecoder();
  let buf = '';
  let event = 'message';
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true });
    // SSE 用空行分帧，逐帧处理而不是等整个流结束。
    let i;
    while ((i = buf.indexOf('\n\n')) !== -1) {
      const frame = buf.slice(0, i);
      buf = buf.slice(i + 2);
      let data = '';
      for (const line of frame.split('\n')) {
        if (line.startsWith('event:')) event = line.slice(6).trim();
        else if (line.startsWith('data:')) data += line.slice(5).trim();
      }
      if (event === 'result') return JSON.parse(data);
      if (data && onProgress) {
        const ev = JSON.parse(data);
        // 服务端把失败作为一帧发来（流已开始，改不了状态码）。
        if (ev.step === 'error') throw new Error(ev.detail || '清理失败');
        onProgress(ev);
      }
      event = 'message';
    }
  }
  throw new Error('连接中断，未收到执行结果');
}

// ---------- 工具：旧版残留清理 ----------

// legacyView 是最近一次扫描结果。执行时只回传它的指纹，代理自己重扫并比对，
// 页面不传任何路径：删什么只由代理的扫描决定，页面只能说「就是我看到的这份」。
let legacyView = null;
let legacyHintLoaded = false;

function sizeText(n) {
  n = Number(n || 0);
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  if (n < 1024 * 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + ' MB';
  return (n / 1024 / 1024 / 1024).toFixed(2) + ' GB';
}

async function getJSON(path) {
  const r = await fetch(path, { headers: { 'Accept': 'application/json' } });
  let data = {};
  try { data = await r.json(); } catch (e) {}
  if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
  return data;
}

function loadTools() {
  if (legacyView) renderLegacyScan(legacyView);
  else $('legacyScan').innerHTML = empty('点「扫描」查看这台机器上的旧版残留。扫描只读，不会改任何文件。');
  loadLegacyArchives();
}

// loadLegacyHint 在概览页提示有残留（需求 3.4）。每次打开页面只扫一次，
// 不放进 10 秒轮询；只提示、只给链接，从不自动执行清理。
async function loadLegacyHint() {
  if (legacyHintLoaded) return;
  legacyHintLoaded = true;
  try {
    const v = await getJSON('/api/tools/legacy/scan');
    legacyView = v;
    renderLegacyHint(v);
  } catch (e) {
    // 还没对账等情况下扫不了，概览上不提示即可；工具页会显示原因。
    $('legacyHint').innerHTML = '';
  }
}

function renderLegacyHint(v) {
  const n = (v.items || []).filter((x) => x.action !== 'list').length;
  if (!v || v.empty || !n) { $('legacyHint').innerHTML = ''; return; }
  $('legacyHint').innerHTML = '<div class="banner">发现 ' + esc(n) + ' 项旧版 Dec 残留（约 ' +
    esc(sizeText(v.archive_bytes)) + '）。 <button class="act" onclick="show(&quot;tools&quot;)">去工具页查看</button></div>';
}

async function scanLegacy() {
  // 扫描要遍历家目录与所有项目，同样能跑很久；清理进行中更不该再扫，
  // 否则扫出来的是删到一半的中间状态，指纹对不上会让清理被拒。
  if (legacyBusy) return;
  legacyBusy = true;
  $('legacyResult').innerHTML = '';
  $('legacyScan').innerHTML = empty('正在扫描…');
  try {
    legacyView = await getJSON('/api/tools/legacy/scan');
    $('legacyScanAt').textContent = '扫描于 ' + new Date().toLocaleTimeString();
    renderLegacyScan(legacyView);
    renderLegacyHint(legacyView);
  } catch (e) {
    legacyView = null;
    $('legacyScan').innerHTML = err('扫描失败：' + e.message);
  } finally {
    legacyBusy = false;
  }
}

function legacyGroups(v, wantList) {
  const groups = [];
  const by = {};
  for (const it of (v.items || [])) {
    if ((it.action === 'list') !== wantList) continue;
    if (!by[it.rule]) {
      by[it.rule] = { rule: it.rule, title: ((v.rules || {})[it.rule] || {}).title || it.rule, items: [], size: 0 };
      groups.push(by[it.rule]);
    }
    by[it.rule].items.push(it);
    by[it.rule].size += Number(it.size || 0);
  }
  return groups;
}

function legacyPathLine(it) {
  let s = esc(it.path);
  if (it.action === 'strip' && (it.entries || []).length) {
    s += ' <span class="sub" style="margin:0">只删其中：' + esc(it.entries.join('、')) + '</span>';
  } else if (it.action === 'list' && (it.entries || []).length) {
    s += ' <span class="sub" style="margin:0">' + esc(it.entries.join('；')) + '</span>';
  }
  return '<span class="pathline">' + s + '</span>';
}

function legacyTable(groups, withSize) {
  let html = '<table><thead><tr><th>规则</th><th>说明</th><th>条目</th>' + (withSize ? '<th>体积</th>' : '') +
    '<th>路径</th></tr></thead><tbody>';
  for (const g of groups) {
    html += '<tr><td class="mono nowrap">' + esc(g.rule) + '</td><td>' + esc(g.title) + '</td><td class="nowrap">' +
      esc(g.items.length) + '</td>' + (withSize ? '<td class="nowrap">' + esc(sizeText(g.size)) + '</td>' : '') +
      '<td class="mono paths">' + g.items.map(legacyPathLine).join('') + '</td></tr>';
  }
  return html + '</tbody></table>';
}

function renderLegacyScan(v) {
  let html = '';
  const del = legacyGroups(v, false);
  const listed = legacyGroups(v, true);
  if (v.empty || !del.length) {
    html += empty('未发现旧版残留。');
  } else {
    const n = del.reduce((a, g) => a + g.items.length, 0);
    html += '<p class="sub" style="margin:0 0 10px">共 ' + esc(n) + ' 项，归档前约 ' + esc(sizeText(v.archive_bytes)) +
      '。扫描范围包括 ' + esc((v.projects || []).length) + ' 个项目。</p>';
    html += legacyTable(del, true);
    html += '<div class="toolbar" style="margin-top:12px"><button class="pri hot" onclick="runLegacyCleanup()">归档并清理</button></div>';
  }
  if (listed.length) {
    html += '<h3 style="margin-top:16px">仅列出，不会删除</h3>';
    html += '<p class="sub" style="margin:0 0 10px">旧版留下、但可能还在用的凭据：钥匙串里的 Git 凭据无法归档；SSH 与项目 .secrets 只在新系统还没接管那个位置时出现在这里，接管后不在云端期望里的会转入上面的清理。请确认不再需要后自行处理。</p>';
    html += legacyTable(listed, false);
  }
  if ((v.skipped || []).length) {
    html += '<details style="margin-top:12px"><summary class="sub">被排除的 ' + esc(v.skipped.length) +
      ' 项（属于新系统或受保护，不会动）</summary><table><tbody>';
    for (const s of v.skipped) {
      html += '<tr><td class="mono nowrap">' + esc(s.rule) + '</td><td class="mono paths">' + esc(s.path) +
        '</td><td>' + esc(s.reason) + '</td></tr>';
    }
    html += '</tbody></table></details>';
  }
  for (const w of (v.warnings || [])) html += '<div class="warn" style="margin-top:8px">' + esc(w) + '</div>';
  $('legacyScan').innerHTML = html;
}

// legacyBusy 是清理进行中的标志。
//
// 后端会拒绝并发的清理，但那要等一个请求往返；页面必须先自己挡住，
// 否则用户在几秒钟的等待里能点出好几次，每次都弹一次确认框。
let legacyBusy = false;

// runLegacyCleanup 一次确认后执行（需求 3.2）。
function runLegacyCleanup() {
  const v = legacyView;
  if (!v || legacyBusy) return;
  const n = (v.items || []).filter((x) => x.action !== 'list').length;
  confirmDo('归档并清理旧版残留',
    '将清理上面列出的 ' + n + ' 项（约 ' + sizeText(v.archive_bytes) + '）。先整体压缩归档并校验，校验通过才删除；归档保留 365 天，可还原。' +
    '项目里被 git 跟踪的文件会自动提交，能快进时推送。如果确认前残留有变化，会要求重新扫描。' +
    '清理可能需要几分钟，期间页面会显示进度，请不要关闭。',
    async () => {
      legacyBusy = true;
      // 立刻把按钮换掉：confirmDo 的确认框要等用户点，关闭后到请求返回之间
      // 还有一段空档，这段时间内按钮必须已经是禁用态。
      renderLegacyBusy(0, 0, '正在开始…');
      try {
        const res = await postProgress('/api/tools/legacy/execute/stream', { fingerprint: v.fingerprint },
          (ev) => renderLegacyBusy(ev.done, ev.total, legacyProgressText(ev)));
        legacyView = null;
        $('legacyScan').innerHTML = '';
        renderLegacyResult(res);
        $('legacyHint').innerHTML = '';
        loadLegacyArchives();
      } finally {
        // 失败也要解除：不解锁的话一次失败之后就再也点不动了。
        legacyBusy = false;
      }
    }, { danger: true, okText: '归档并清理' });
}

// legacyProgressText 把一帧进度写成人话。
function legacyProgressText(ev) {
  const step = ev.step || '处理';
  // total 为 0 表示服务端也不知道有多少项（例如提交阶段），
  // 这时硬凑百分比只会显示「0%」或「NaN%」，不如只说在做什么。
  if (!ev.total) return step + (ev.detail ? '：' + ev.detail : '') + '…';
  return step + ' ' + ev.done + '/' + ev.total + (ev.detail ? '：' + ev.detail : '');
}

// renderLegacyBusy 显示进行中的进度条。
//
// 占住扫描区：结果出来前那里还留着「归档并清理」按钮，用户会以为没点上又点一次。
function renderLegacyBusy(done, total, text) {
  const pct = total > 0 ? Math.round((done / total) * 100) : 0;
  const bar = total > 0
    ? '<div style="height:6px;background:var(--line);border-radius:3px;overflow:hidden;margin:8px 0">' +
      '<div style="height:100%;width:' + pct + '%;background:var(--ok);transition:width .2s"></div></div>' +
      '<p class="sub" style="margin:0">' + esc(text) + '（' + pct + '%）</p>'
    : '<p class="sub" style="margin:0">' + esc(text) + '</p>';
  $('legacyScan').innerHTML =
    '<div class="card" style="margin:0">' +
    '<p style="margin:0 0 4px"><b>正在归档并清理…</b></p>' +
    bar +
    '<p class="sub" style="margin:8px 0 0">正在删除文件，请勿关闭页面或让电脑休眠。</p></div>';
}

const LEGACY_STATUS = { deleted: ['已删除', 'ok'], stripped: ['已删条目', 'ok'], skipped: ['已跳过', 'warn'], failed: ['失败', 'bad'] };
const REPO_STATUS = { pushed: ['已提交并推送', 'ok'], committed: ['已提交未推送', 'warn'], skipped: ['未提交', 'bad'] };

function renderLegacyResult(res) {
  if (res.empty) { $('legacyResult').innerHTML = empty('未发现旧版残留，没有产生归档。'); return; }
  let html = '<h3 style="margin-top:16px">清理结果</h3>';
  if (res.archive) html += row('归档', res.archive.id);
  html += '<table><thead><tr><th>结果</th><th>路径</th><th>说明</th></tr></thead><tbody>';
  for (const r of (res.items || [])) {
    const st = LEGACY_STATUS[r.status] || [r.status, ''];
    let note = r.reason || '';
    if ((r.removed || []).length) note += (note ? '；' : '') + '删掉：' + r.removed.join('、');
    if ((r.stopped || []).length) note += (note ? '；' : '') + '先结束了进程：' + r.stopped.join('、');
    html += '<tr><td class="nowrap"><span class="tag ' + st[1] + '">' + esc(st[0]) + '</span></td><td class="mono paths">' +
      esc(r.item.path) + '</td><td>' + esc(note || '—') + '</td></tr>';
  }
  html += '</tbody></table>';
  if ((res.repos || []).length) {
    html += '<h3 style="margin-top:16px">项目仓库</h3><table><thead><tr><th>仓库</th><th>结果</th><th>说明</th></tr></thead><tbody>';
    for (const rr of res.repos) {
      const st = REPO_STATUS[rr.status] || [rr.status, ''];
      let note = esc(rr.reason || (rr.commit ? '提交 ' + rr.commit.slice(0, 12) : '—'));
      for (const x of (rr.excluded || [])) note += '<span class="pathline">未放进提交：' + esc(x) + '</span>';
      for (const m of (rr.manual || [])) note += '<span class="pathline mono">' + esc(m) + '</span>';
      html += '<tr><td class="mono paths">' + esc(rr.repo) + '</td><td class="nowrap"><span class="tag ' + st[1] + '">' +
        esc(st[0]) + '</span></td><td>' + note + '</td></tr>';
    }
    html += '</tbody></table>';
  }
  $('legacyResult').innerHTML = html;
}

async function loadLegacyArchives() {
  try {
    const d = await getJSON('/api/tools/legacy/archives');
    const list = d.archives || [];
    if (!list.length) { $('legacyArchives').innerHTML = empty('还没有清理归档。'); return; }
    let html = '<table><thead><tr><th>时间</th><th>条目</th><th>原始体积</th><th>压缩后</th><th>到期</th><th></th></tr></thead><tbody>';
    for (const a of list) {
      const id = esc(a.id);
      html += '<tr><td class="nowrap">' + esc(when(a.created_at)) + '<span class="pathline mono">' + id + '</span></td><td>' +
        esc(a.items) + '</td><td class="nowrap">' + esc(sizeText(a.bytes)) + '</td><td class="nowrap">' +
        esc(sizeText(a.compressed_size)) + '</td><td class="nowrap">' + esc(when(a.expires_at)) + '</td><td class="nowrap">';
      if (a.problem) {
        html += '<span class="bad">' + esc(a.problem) + '</span> ';
      } else {
        html += '<button class="act" onclick="openLegacyArchive(&quot;' + id + '&quot;)">查看</button> ' +
          '<button class="act" onclick="restoreLegacy(&quot;' + id + '&quot;)">整份还原</button> ';
      }
      html += '<button class="danger" onclick="deleteLegacyArchive(&quot;' + id + '&quot;)">删除</button></td></tr>';
    }
    $('legacyArchives').innerHTML = html + '</tbody></table>';
  } catch (e) {
    $('legacyArchives').innerHTML = err('读取归档失败：' + e.message);
  }
}

async function openLegacyArchive(id) {
  try {
    const a = await getJSON('/api/tools/legacy/archive?id=' + encodeURIComponent(id));
    let html = '<h3 style="margin-top:16px">归档 ' + esc(id) + '</h3><table><thead><tr><th>规则</th><th>路径</th><th></th></tr></thead><tbody>';
    (a.items || []).forEach((it, i) => {
      html += '<tr><td class="mono nowrap">' + esc(it.rule) + '</td><td class="mono paths">' + legacyPathLine(it) +
        '</td><td><button class="act" onclick="restoreLegacy(&quot;' + esc(id) + '&quot;,' + i + ')">还原</button></td></tr>';
    });
    $('legacyArchive').innerHTML = html + '</tbody></table>';
  } catch (e) {
    $('legacyArchive').innerHTML = err('读取归档失败：' + e.message);
  }
}

// restoreLegacy 还原整份（index 省略）或一项（需求 6.3）。
function restoreLegacy(id, index) {
  const one = typeof index === 'number';
  confirmDo(one ? '还原这一项' : '整份还原归档',
    '原路径已存在时不会覆盖，会写到旁边的 .restored-<时间戳>；改过条目的配置文件总是写到旁边，请对比后自行合并。项目里的文件还原后不会自动提交。',
    async () => {
      const res = await postJSON('/api/tools/legacy/restore', { id: id, indexes: one ? [index] : [] });
      let html = '<h3 style="margin-top:16px">还原结果</h3><table><tbody>';
      for (const r of (res.items || [])) {
        let note = r.ok ? (r.renamed ? '原路径已存在，写到了旁边' : '已还原') : (r.reason || '失败');
        for (const x of (r.notes || [])) note += '；' + x;
        html += '<tr><td class="nowrap"><span class="tag ' + (r.ok ? 'ok' : 'bad') + '">' + (r.ok ? '成功' : '失败') +
          '</span></td><td class="mono paths">' + esc(r.dest || r.item.path) + '</td><td>' + esc(note) + '</td></tr>';
      }
      $('legacyArchive').innerHTML = html + '</tbody></table>';
    }, { okText: '还原' });
}

// deleteLegacyArchive 立即删除一份归档（需求 6.4）。
function deleteLegacyArchive(id) {
  confirmDo('删除归档', '删除后这份归档里的文件就再也不能还原了。到期的归档会自动删除，一般不需要手动删。',
    async () => {
      await postJSON('/api/tools/legacy/delete', { id: id });
      $('legacyArchive').innerHTML = '';
      await loadLegacyArchives();
    }, { danger: true, okText: '删除' });
}

// ---------- 设置 ----------

// 间隔的候选值。边界由服务端在响应里给出，这里只是"给人选"的预设，
// 真正的合法区间仍以服务端返回的 min/max 为准（见 renderUpdateInterval）。
const INTERVAL_CHOICES = [
  [900, '每 15 分钟'],
  [1800, '每 30 分钟'],
  [3600, '每 1 小时'],
  [10800, '每 3 小时'],
  [21600, '每 6 小时'],
  [43200, '每 12 小时'],
  [86400, '每 24 小时']
];

// settingsCache 记住上一次读到的设置，保存时用来判断有没有真的改动。
let settingsCache = null;

async function loadSettings() {
  try {
    const s = await api('settings', {});
    settingsCache = s;
    renderUpdateInterval(s);
  } catch (e) {
    // 离线时也要看得懂这一页：说清谁能改、改在哪，而不是只留一个空下拉框。
    $('settingsUpdate').innerHTML = err('读取云端设置失败：' + e.message);
    $('updateIntervalHint').textContent = '';
    $('updateInterval').innerHTML = '';
  }
  // 本机视角：代理实际拿到的间隔只能来自握手，与云端是否一致值得看一眼。
  try {
    const r = await fetch('/api/status', { headers: { 'Accept': 'application/json' } });
    const st = await r.json();
    let html = '';
    html += row('代理版本', st.version);
    html += row('当前间隔', st.update_interval_sec ?
      (st.update_interval_sec + ' 秒（约 ' + Math.round(st.update_interval_sec / 60) + ' 分钟）') :
      '尚未握手，按默认 1 小时');
    $('settingsLocal').innerHTML = html;
  } catch (e) {
    $('settingsLocal').innerHTML = err('读取本机状态失败：' + e.message);
  }
}

// renderUpdateInterval 按服务端给出的边界渲染选项。
//
// 不把 15 分钟到 24 小时写死在前端：边界改了以后，写死的选项会让页面
// 提交一个服务端会拒绝的值，用户看到的是"保存失败"而不是"这项不支持"。
function renderUpdateInterval(s) {
  const min = s.min_update_check_interval_sec || 900;
  const max = s.max_update_check_interval_sec || 86400;
  const cur = s.update_check_interval_sec;
  const sel = $('updateInterval');
  let html = '';
  let matched = false;
  for (const [sec, label] of INTERVAL_CHOICES) {
    if (sec < min || sec > max) continue;
    if (sec === cur) matched = true;
    html += '<option value="' + sec + '">' + esc(label) + '（' + sec + ' 秒）</option>';
  }
  // 云端存的是一个不在预设里的数（例如别人用 CLI 设的），也要能显示出来，
  // 否则页面会默默跳到另一个值上，用户一保存就把它改掉了。
  if (!matched) {
    html = '<option value="' + cur + '">当前值：' + cur + ' 秒</option>' + html;
  }
  sel.innerHTML = html;
  sel.value = String(cur);

  const at = s.updated_at ? ('最后修改：' + when(s.updated_at)) : '还没改过，用的是默认值';
  $('updateIntervalHint').textContent = at + '；允许范围 ' + min + ' 到 ' + max + ' 秒。';
}

function saveUpdateInterval() {
  const sec = parseInt($('updateInterval').value, 10);
  if (!sec || isNaN(sec)) return;
  const cur = settingsCache ? settingsCache.update_check_interval_sec : null;
  if (cur === sec) {
    $('updateIntervalHint').textContent = '间隔没有变化。';
    return;
  }
  confirmDo('修改自动更新检查间隔',
    '改成 ' + sec + ' 秒（约 ' + Math.round(sec / 60) + ' 分钟）后，全部设备都会按新节奏检查更新。已经开始的等待不会重算，下一次检查起生效。',
    async () => {
      const s = await api('settings', { update_check_interval_sec: sec });
      settingsCache = s;
      renderUpdateInterval(s);
      await loadSettings();
    }, { okText: '保存' });
}

// ---------- 设备视角 ----------

let dvSelectedID = '';
let dvSubTab = 'assets';
let dvDevices = [];
let dvDetail = null;
let dvLocalID = '';
let dvLocalStatus = null;
let dvItemFilter = 'all';
let dvItemPlane = 'all';
let dvItemSearch = '';
let dvSecFilter = 'all';
let dvSecView = 'secret';
let dvSecSearch = '';
let dvOvRange = 'all';
let dvOvSearch = '';
let dvBundleView = null;
let dvLoadSeq = 0;
let dvFollowUpTimer = null;

function dvScheduleFollowUp(deviceID) {
  if (dvFollowUpTimer) clearTimeout(dvFollowUpTimer);
  dvFollowUpTimer = setTimeout(() => {
    dvFollowUpTimer = null;
    if ($('page-device-view').classList.contains('on') && dvSelectedID === deviceID) {
      loadDvDetail(deviceID, true);
    }
  }, 2500);
}

async function loadDeviceView(keepSelection) {
  const seq = ++dvLoadSeq;
  try {
    const [devResp, statusResp] = await Promise.all([
      api('devices'),
      fetch('/api/status', { cache: 'no-store', headers: { 'Accept': 'application/json' } }).then((r) => r.ok ? r.json() : null).catch(() => null)
    ]);
    if (seq !== dvLoadSeq) return;
    dvDevices = devResp.devices || [];
    dvLocalStatus = statusResp || null;
    dvLocalID = (statusResp && statusResp.device_id) || '';
    const active = dvDevices.filter((x) => !x.revoked);
    const online = active.filter((x) => x.online).length;
    const drifted = active.filter((x) => (x.drift || 0) > 0 || (x.too_old || 0) > 0).length;
    $('dvSummary').innerHTML =
      '<span class="tag">' + esc(active.length) + ' 台设备</span> ' +
      '<span class="tag ok">' + esc(online) + ' 在线</span>' +
      (drifted ? ' <span class="tag warn">' + esc(drifted) + ' 待处理</span>' : '');

    if (!keepSelection || !dvDevices.some((x) => x.id === dvSelectedID)) {
      if (dvLocalID && dvDevices.some((x) => x.id === dvLocalID)) {
        dvSelectedID = dvLocalID;
      } else if (active.length) {
        dvSelectedID = active[0].id;
      } else if (dvDevices.length) {
        dvSelectedID = dvDevices[0].id;
      } else {
        dvSelectedID = '';
      }
      dvBundleView = null;
    }
    renderDvDeviceBar();
    if (!dvSelectedID) {
      dvDetail = null;
      $('dvWorkbench').innerHTML = '<div class="card">' + empty('还没有登记任何设备。') + '</div>';
      return;
    }
    await loadDvDetail(dvSelectedID, false);
  } catch (e) {
    if (seq !== dvLoadSeq) return;
    $('dvDeviceBar').innerHTML = err('读取设备失败：' + e.message);
    $('dvWorkbench').innerHTML = '';
  }
}

function dvRunWithDirtyGuard(action, onCancel) {
  if (dvBundleView && dvBundleView.dirty) {
    confirmDo('有未保存修改', '切换或返回会丢弃当前文件的未保存改动，确定继续吗？', async () => {
      dvBundleView.dirty = false;
      action();
    }, { danger: true, okText: '放弃并继续' });
    if (onCancel) {
      const dlg = $('confirmDlg');
      dlg.addEventListener('close', () => {
        if (dvBundleView && dvBundleView.dirty) onCancel();
      }, { once: true });
    }
    return;
  }
  action();
}

function renderDvDeviceBar() {
  const el = $('dvDeviceBar');
  if (!dvDevices.length) {
    el.innerHTML = empty('暂无设备');
    return;
  }
  const active = dvDevices.filter((x) => !x.revoked);
  const revoked = dvDevices.filter((x) => x.revoked);
  const reqVer = dvDetail && dvDetail.required_version ? dvDetail.required_version : '';

  const optText = (x) => {
    const parts = [x.name || x.id];
    const tags = [];
    if (dvLocalID && x.id === dvLocalID) tags.push('本机');
    if (x.revoked) tags.push('已吊销');
    else tags.push(x.online ? '在线' : '离线');
    if (!x.revoked && reqVer && x.reported_version && x.reported_version !== reqVer) tags.push('需更新');
    else if (!x.revoked && (x.drift || 0) > 0) tags.push('差异 ' + x.drift);
    else if (!x.revoked && (x.too_old || 0) > 0) tags.push('待升级 ' + x.too_old);
    return parts[0] + '（' + tags.join(' · ') + '）';
  };

  let opts = '';
  if (active.length) {
    opts += '<optgroup label="活跃设备（' + esc(active.length) + '）">' +
      active.map((x) => '<option value="' + esc(x.id) + '"' + (x.id === dvSelectedID ? ' selected' : '') + '>' + esc(optText(x)) + '</option>').join('') +
      '</optgroup>';
  }
  if (revoked.length) {
    opts += '<optgroup label="已吊销（' + esc(revoked.length) + '）">' +
      revoked.map((x) => '<option value="' + esc(x.id) + '"' + (x.id === dvSelectedID ? ' selected' : '') + '>' + esc(optText(x)) + '</option>').join('') +
      '</optgroup>';
  }

  const cur = dvDevices.find((x) => x.id === dvSelectedID) || null;
  let tagsHTML = '';
  let opsHTML = '';
  if (cur) {
    const isLocal = dvLocalID && cur.id === dvLocalID;
    const stateTag = cur.revoked ? '<span class="tag bad">已吊销</span>'
      : (cur.online ? '<span class="tag ok">在线</span>' : '<span class="tag warn">离线</span>');
    const kindText = cur.kind === 'mine' ? '我的设备' : '只接收';
    const aligned = cur.reported_version && reqVer ? cur.reported_version === reqVer : null;
    tagsHTML = stateTag +
      (isLocal ? ' <span class="tag">当前本机</span>' : '') +
      ' <span class="tag">' + esc(kindText) + '</span>' +
      (cur.revoked || aligned === null ? '' : (aligned ? ' <span class="tag ok">' + esc(cur.reported_version) + '</span>' : ' <span class="tag bad">需更新 ' + esc(reqVer) + '</span>')) +
      (!cur.revoked && (cur.drift || 0) > 0 ? ' <span class="tag warn">差异 ' + esc(cur.drift) + '</span>' : '');

    opsHTML = '<button type="button" class="act" data-dv-op="rename">重命名</button>';
    if (!cur.revoked) {
      const nextKindLabel = cur.kind === 'mine' ? '改为只接收' : '改为我的设备';
      opsHTML += ' <button type="button" class="act" data-dv-op="kind">' + nextKindLabel + '</button>';
      if (!isLocal) {
        opsHTML += ' <button type="button" class="danger" data-dv-op="revoke">吊销</button>';
      }
    }
  }

  el.innerHTML = '<div class="dv-picker">' +
    '<select id="dvDeviceSelect" aria-label="切换设备">' + opts + '</select>' +
    '<div class="dv-picker-tags">' + tagsHTML + '</div>' +
    '</div>' +
    '<div class="toolbar" style="margin:0">' + opsHTML + '</div>';

  const sel = $('dvDeviceSelect');
  sel.addEventListener('change', () => {
    const id = sel.value;
    if (!id || id === dvSelectedID) return;
    dvRunWithDirtyGuard(() => {
      dvSelectedID = id;
      dvBundleView = null;
      renderDvDeviceBar();
      loadDvDetail(id, false);
    }, () => {
      sel.value = dvSelectedID;
    });
  });

  if (cur) {
    el.querySelectorAll('[data-dv-op]').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (btn.dataset.dvOp === 'rename') dvRenameDevice(cur);
        if (btn.dataset.dvOp === 'kind') dvSetDeviceKind(cur);
        if (btn.dataset.dvOp === 'revoke') dvRevokeDevice(cur);
      });
    });
  }
}

async function loadDvDetail(deviceID, quiet) {
  const box = $('dvWorkbench');
  if (!quiet) box.innerHTML = '<div class="card">' + empty('正在读取设备详情…') + '</div>';
  try {
    const detail = await api('device_detail', { device_id: deviceID });
    if (dvSelectedID !== deviceID) return;
    dvDetail = detail;
    const idx = dvDevices.findIndex((x) => x.id === detail.device.id);
    if (idx >= 0) dvDevices[idx] = detail.device;
    renderDvDeviceBar();
    renderDvMain();
  } catch (e) {
    if (dvSelectedID !== deviceID) return;
    box.innerHTML = '<div class="card">' + err('读取设备详情失败：' + e.message) + '</div>';
  }
}

function dvStatusTag(status) {
  const text = { landed: '已落地', drift: '待重发', pending: '待同步', rejected: '被拒', too_old: '代理过旧', render_error: '渲染失败' };
  const cls = { landed: 'ok', drift: 'warn', pending: 'warn', rejected: 'bad', too_old: 'bad', render_error: 'bad' };
  return '<span class="tag ' + (cls[status] || '') + '">' + esc(text[status] || status) + '</span>';
}

function dvGrantStatus(p, deviceOnline) {
  const g = p.cloud_grant || null;
  const ls = p.local_state || null;
  if (ls && ls.error) {
    return { label: '目录校验失败', cls: 'bad', note: ls.error, noteCls: 'bad' };
  }
  if (g && g.mode === 'revoked') {
    if (ls && ls.authorized) {
      return {
        label: '撤销下发中',
        cls: 'warn',
        note: deviceOnline ? '等待设备下次对账后移除本机授权。' : '设备当前离线，上线后自动移除本机授权。',
        noteCls: 'warn'
      };
    }
    return { label: '未授权', cls: '', note: '已撤销远程授权。', noteCls: '' };
  }
  if (ls && ls.authorized) {
    const same = sameDvPath(ls.path, p.path);
    if (!same) {
      return {
        label: '授权路径不一致',
        cls: 'warn',
        note: '本机已授权路径为 ' + ls.path + '，与云端路径不同。',
        noteCls: 'warn'
      };
    }
    const scopeText = ls.external_scope === 'skills-and-rules' ? ' · Skill / Rule' :
      ls.external_scope === 'skills' ? ' · 仅 Skill' : '';
    if (g && g.mode === 'authorized' && (g.external_scope || '') !== (ls.external_scope || '')) {
      return {
        label: '授权范围下发中',
        cls: 'warn',
        note: '当前生效：' + (ls.external_scope || '主目录内') + '；等待应用新范围。',
        noteCls: 'warn'
      };
    }
    return { label: '已授权生效' + scopeText, cls: 'ok', note: '', noteCls: '' };
  }
  if (g && g.mode === 'authorized') {
    return {
      label: '授权下发中',
      cls: 'warn',
      note: deviceOnline ? '指令已下发，等待设备确认目录并上报结果。' : '设备当前离线，上线后自动校验并授权。',
      noteCls: 'warn'
    };
  }
  return { label: '未授权', cls: '', note: '授权前不会向该目录同步项目资产。', noteCls: '' };
}

function sameDvPath(a, b) {
  return projectPathKey(a || '') === projectPathKey(b || '');
}

function dvLooksOutsideHome(path, homeDir) {
  if (!path || !homeDir) return null;
  const p = projectPathKey(path).replace(/\/+$/, '');
  const h = projectPathKey(homeDir).replace(/\/+$/, '');
  return !(p === h || p.startsWith(h + '/'));
}

function dvItemStats(list) {
  const total = list.length;
  let landed = 0;
  let issues = 0;
  for (const it of list) {
    if (it.status === 'landed') landed++;
    else issues++;
  }
  return { total: total, landed: landed, issues: issues };
}

function dvStatsBadge(st, emptyText) {
  if (!st.total) return '<span class="tag">' + esc(emptyText || '—') + '</span>';
  if (st.issues > 0) return '<span class="tag warn">异常 ' + esc(st.issues) + '/' + esc(st.total) + '</span>';
  return '<span class="tag ok">已落地 ' + esc(st.landed) + '/' + esc(st.total) + '</span>';
}

function dvRatioBadge(st, emptyText) {
  if (!st.total) return '<span class="tag">' + esc(emptyText || '—') + '</span>';
  if (st.issues > 0) {
    return '<span class="tag warn" title="已落地 ' + esc(st.landed) + ' / 共 ' + esc(st.total) + '，' + esc(st.issues) + ' 项异常">' +
      esc(st.landed) + '/' + esc(st.total) + '</span>';
  }
  return '<span class="tag ok" title="全部已落地">' + esc(st.landed) + '/' + esc(st.total) + '</span>';
}

function dvSubIcon(subscribed, yesTitle, noTitle) {
  if (subscribed) {
    const label = yesTitle || '已订阅';
    return '<span class="dv-sub-ico on" role="img" aria-label="' + esc(label) + '" title="' + esc(label) + '">' +
      '<svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">' +
      '<circle cx="8" cy="8" r="6.5" stroke="currentColor" stroke-width="1.5"/>' +
      '<path d="M5 8.2L7 10.2L11.2 6" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>' +
      '</svg></span>';
  }
  const label = noTitle || '未订阅';
  return '<span class="dv-sub-ico off" role="img" aria-label="' + esc(label) + '" title="' + esc(label) + '">' +
    '<svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">' +
    '<circle cx="8" cy="8" r="6.5" stroke="currentColor" stroke-width="1.5"/>' +
    '</svg></span>';
}

function bindDvSearch(id, onInput) {
  const el = $(id);
  if (!el) return;
  el.addEventListener('input', () => {
    onInput(el.value || '');
  });
}

function dvParseAssetID(id) {
  const raw = String(id || '');
  if (!raw.startsWith('asset:')) {
    return { bundle: '', item: raw };
  }
  const rest = raw.slice(6);
  const idx = rest.indexOf(':');
  if (idx < 0) return { bundle: rest, item: '' };
  const bundle = rest.slice(0, idx);
  let item = rest.slice(idx + 1);
  if (item.startsWith('@')) {
    const idx2 = item.indexOf(':');
    if (idx2 >= 0) item = item.slice(idx2 + 1);
  }
  return { bundle: bundle, item: item };
}

function dvBundleExists(name) {
  if (!name || !dvDetail) return false;
  return (dvDetail.user_bundles || []).some((b) => b.name === name) ||
    (dvDetail.project_bundles || []).some((b) => b.name === name);
}

function dvKindLabel(kind) {
  const map = {
    file: '受控文件 / 凭据',
    env: '环境变量',
    mcp: 'MCP 服务',
    rule: 'Rule 规则',
    skill: 'Skill 技能'
  };
  return map[kind] || '告警 / 其他';
}

function dvSecretRefContext(d) {
  const userSub = {};
  const projByBundle = {};
  const bundleScope = {};
  const itemsByRef = {};
  for (const b of (d.user_bundles || [])) {
    bundleScope[b.name] = b.scope || 'user';
    if (b.subscribed) userSub[b.name] = true;
  }
  for (const b of (d.project_bundles || [])) {
    bundleScope[b.name] = b.scope || 'project';
  }
  for (const p of (d.projects || [])) {
    const label = p.name || p.id;
    for (const bn of (p.bundles || [])) {
      if (!projByBundle[bn]) projByBundle[bn] = [];
      if (!projByBundle[bn].includes(label)) projByBundle[bn].push(label);
    }
  }
  for (const it of (d.items || [])) {
    if (!it.bundle || !it.path) continue;
    const key = it.bundle + '\x00' + it.path;
    if (!itemsByRef[key]) itemsByRef[key] = [];
    itemsByRef[key].push(it);
  }
  return {
    userSub: userSub,
    projByBundle: projByBundle,
    bundleScope: bundleScope,
    itemsByRef: itemsByRef
  };
}

function renderDvRefItemHTML(ref, ctx, returnTab, isDeviceRef) {
  const bundle = ref.bundle || '';
  const item = ref.item || '';
  const matched = (ctx.itemsByRef[bundle + '\x00' + item] || []);
  const pathsTitle = matched.reduce((acc, it) => acc.concat(it.paths || []), []).join('\n');
  const titleAttr = pathsTitle ? ' title="' + esc(pathsTitle) + '"' : '';
  const label = item ? (bundle + ' / ' + item) : bundle;
  let html = '<div class="dv-ref-item">';
  if (dvBundleExists(bundle)) {
    html += '<button type="button" class="dv-linkbtn mono" data-dv-open-bundle="' + esc(bundle) +
      '" data-dv-open-tab="' + esc(returnTab) + '" data-dv-open-view="edit" data-dv-open-file="' +
      esc(item) + '"' + titleAttr + '>' + esc(label) + '</button>';
  } else {
    html += '<span class="mono"' + titleAttr + '>' + esc(label) + '</span>';
  }
  if (matched.length && matched[0].kind) {
    html += ' <span class="tag">' + esc(matched[0].kind) + '</span>';
  }
  if (isDeviceRef) {
    if (ctx.userSub[bundle]) {
      html += ' <span class="tag ok">全局</span>';
    }
    const projs = ctx.projByBundle[bundle] || [];
    for (const pn of projs) {
      html += ' <span class="tag ok">项目: ' + esc(pn) + '</span>';
    }
    const bad = matched.find((it) => it.status !== 'landed');
    if (bad) {
      html += ' ' + dvStatusTag(bad.status);
    }
  } else {
    const scope = ctx.bundleScope[bundle];
    const scopeLabel = scope === 'user' ? '全局 · 未订阅' : (scope === 'project' ? '项目 · 未订阅' : '未订阅');
    html += ' <span class="tag">' + esc(scopeLabel) + '</span>';
  }
  html += '</div>';
  return html;
}

function dvBundleSecrets(bundleName) {
  const d = dvDetail || {};
  const map = {};
  for (const s of (d.secrets || [])) {
    const refs = (s.all_refs && s.all_refs.length ? s.all_refs : (s.device_refs || []));
    const matched = refs.filter((r) => r.bundle === bundleName);
    if (!matched.length) continue;
    const otherRefs = refs.filter((r) => r.bundle !== bundleName);
    map[s.name] = {
      name: s.name,
      notes: s.notes || '',
      updated_at: s.updated_at,
      delivered: !!s.delivered,
      missing: !!s.missing,
      needs_rotation: !!s.needs_rotation,
      bundle_items: matched.map((r) => r.item),
      other_refs: otherRefs
    };
  }
  const allBundles = (d.user_bundles || []).concat(d.project_bundles || []);
  for (const b of allBundles) {
    if (b.name !== bundleName) continue;
    for (const sn of (b.secret_names || [])) {
      if (!map[sn]) {
        map[sn] = { name: sn, notes: '', delivered: false, missing: true, needs_rotation: false, bundle_items: [], other_refs: [] };
      }
    }
  }
  const out = Object.keys(map).map((k) => map[k]);
  out.sort((a, b) => {
    if (a.missing !== b.missing) return a.missing ? -1 : 1;
    if (a.needs_rotation !== b.needs_rotation) return a.needs_rotation ? -1 : 1;
    return a.name.localeCompare(b.name);
  });
  return out;
}

function dvSecretCountCell(bundleName, returnTab) {
  const list = dvBundleSecrets(bundleName);
  if (!list.length) return '—';
  const missing = list.filter((x) => x.missing).length;
  const rotating = list.filter((x) => x.needs_rotation).length;
  let extra = '';
  if (missing > 0) extra = ' <span class="tag bad">缺 ' + esc(missing) + '</span>';
  else if (rotating > 0) extra = ' <span class="tag bad">异常</span>';
  return '<button type="button" class="dv-linkbtn" data-dv-open-bundle="' + esc(bundleName) +
    '" data-dv-open-tab="' + esc(returnTab) + '" data-dv-open-view="secrets">' +
    esc(list.length) + ' 条</button>' + extra;
}

function dvLogicalItemKey(it) {
  const kind = it.kind || 'file';
  const name = it.name || '';
  if (name) return kind + ':' + name;
  const p = it.path || it.id || 'other';
  const parts = p.split('/');
  if (parts.length >= 2) return kind + ':' + parts[0] + '/' + parts[1];
  return kind + ':' + p;
}

function renderDvMain() {
  const d = dvDetail;
  if (!d) return;
  const dev = d.device;
  const reqVer = d.required_version || '';
  const aligned = dev.reported_version && reqVer ? dev.reported_version === reqVer : null;

  let notices = '';
  if (!dev.revoked && !dev.online) {
    notices += '<div class="banner">该设备当前离线。订阅与远程授权改动会先保存到云端，设备上线后自动同步生效。</div>';
  }
  if (!dev.revoked && aligned === false) {
    notices += '<div class="banner bad">该设备版本（' + esc(dev.reported_version) + '）低于要求版本（' + esc(reqVer) + '），对齐前不会接收下发。</div>';
  }
  if (dev.needs_reenroll) {
    notices += '<div class="banner bad">该设备证书来自已重建前的旧 CA，需要在该设备上重新登记。</div>';
  }

  const box = $('dvWorkbench');
  if (dvBundleView) {
    box.innerHTML = notices + '<div id="dvBundlePageHost"></div>';
    renderDvBundlePage();
    return;
  }

  const items = d.items || [];
  const issueCount = items.filter((x) => x.status !== 'landed').length;
  const projects = d.projects || [];
  const projAlertCount = projects.filter((p) => {
    const ls = p.local_state || null;
    return (ls && ls.error) || !(ls && ls.authorized);
  }).length;
  const usedSecrets = (d.secrets || []).filter((x) => x.used_by_device || x.missing);
  const secAlertCount = usedSecrets.filter((x) => x.missing || x.needs_rotation).length;
  const overrides = d.overrides || [];
  const statusAlertCount = (d.render_alerts || []).length + (aligned === false ? 1 : 0);

  const subnav = '<div class="dv-subnav" role="tablist">' +
    '<button type="button" role="tab" data-dv-tab="assets" class="' + (dvSubTab === 'assets' ? 'on' : '') + '">资产与订阅' +
      (issueCount ? ' <span class="tag warn">' + esc(issueCount) + '</span>' : '') + '</button>' +
    '<button type="button" role="tab" data-dv-tab="projects" class="' + (dvSubTab === 'projects' ? 'on' : '') + '">项目（' + esc(projects.length) + '）' +
      (projAlertCount ? ' <span class="tag warn">' + esc(projAlertCount) + '</span>' : '') + '</button>' +
    '<button type="button" role="tab" data-dv-tab="secrets" class="' + (dvSubTab === 'secrets' ? 'on' : '') + '">密钥（' + esc(usedSecrets.length) + '）' +
      (secAlertCount ? ' <span class="tag bad">' + esc(secAlertCount) + '</span>' : '') + '</button>' +
    '<button type="button" role="tab" data-dv-tab="landing" class="' + (dvSubTab === 'landing' ? 'on' : '') + '">落盘明细（' + esc(items.length) + '）' +
      (issueCount ? ' <span class="tag warn">' + esc(issueCount) + '</span>' : '') + '</button>' +
    '<button type="button" role="tab" data-dv-tab="overrides" class="' + (dvSubTab === 'overrides' ? 'on' : '') + '">覆盖记录（' + esc(overrides.length) + '）</button>' +
    '<button type="button" role="tab" data-dv-tab="status" class="' + (dvSubTab === 'status' ? 'on' : '') + '">状态' +
      (statusAlertCount ? ' <span class="tag bad">' + esc(statusAlertCount) + '</span>' : '') + '</button>' +
    '</div>';

  box.innerHTML = notices + subnav + '<div id="dvTabBody"></div>';
  box.querySelectorAll('[data-dv-tab]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvSubTab = btn.dataset.dvTab;
      renderDvMain();
    });
  });

  if (dvSubTab === 'assets') renderDvAssetsTab();
  if (dvSubTab === 'projects') renderDvProjectsTab();
  if (dvSubTab === 'secrets') renderDvSecretsTab();
  if (dvSubTab === 'landing') renderDvLandingTab();
  if (dvSubTab === 'overrides') renderDvOverridesTab();
  if (dvSubTab === 'status') renderDvStatusTab();
}

function renderDvHostsBar(dev, supportedHosts) {
  const hosts = supportedHosts || [];
  if (!hosts.length) return '';
  const disabledSet = {};
  for (const h of (dev.disabled_hosts || [])) disabledSet[h] = true;
  const chips = hosts.map((h) => {
    const off = !!disabledSet[h.name];
    return '<span class="tag ' + (off ? 'off' : 'ok') + '" title="' + esc(h.name + (off ? '（已关闭）' : '（已启用）')) + '">' + esc(h.label || h.name) + '</span>';
  }).join('');
  const enabledCount = hosts.filter((h) => !disabledSet[h.name]).length;
  return '<div class="dv-stat-bar">' +
    '<div class="dv-host-chips"><span style="color:var(--mut);font-size:12px">启用 IDE（' + esc(enabledCount) + '/' + esc(hosts.length) + '）</span>' + chips + '</div>' +
    (dev.revoked ? '' : '<button type="button" class="act" id="dvEditHostsBtn">管理 IDE</button>') +
    '</div>';
}

function renderDvAssetsTab() {
  const d = dvDetail;
  const dev = d.device;
  const body = $('dvTabBody');
  const userBundles = d.user_bundles || [];
  const items = d.items || [];
  const issues = items.filter((it) => it.status !== 'landed');
  const supportedHosts = d.supported_hosts || [];

  let summaryHTML = '';
  if (issues.length > 0) {
    summaryHTML = '<div class="card"><div class="dv-sec-head"><h3 class="bad">同步异常（' + esc(issues.length) + '）</h3>' +
      '<button type="button" class="act" id="dvGotoDiagIssues">去落盘明细筛选异常 →</button></div>' +
      '<table><thead><tr><th>Bundle / 条目</th><th>类型</th><th>状态</th><th>原因</th><th></th></tr></thead><tbody>' +
      issues.slice(0, 20).map((it) =>
        '<tr><td><div class="mono">' + esc(it.bundle || '—') + '</div>' +
        '<div class="mono" style="color:var(--mut)">' + esc(it.path || it.id) + '</div></td>' +
        '<td class="nowrap">' + esc(it.kind || '—') + '</td>' +
        '<td class="nowrap">' + dvStatusTag(it.status) + '</td>' +
        '<td>' + esc(it.reason || '—') + '</td>' +
        '<td class="nowrap">' + (it.bundle ? '<button type="button" class="act" data-dv-open-bundle="' + esc(it.bundle) + '" data-dv-open-view="landing">查看</button>' : '') + '</td></tr>'
      ).join('') +
      '</tbody></table>' +
      (issues.length > 20 ? '<p class="dv-note">仅展示前 20 条，共 ' + esc(issues.length) + ' 条异常。</p>' : '') +
      '</div>';
  } else if (items.length > 0) {
    const bundleSet = {};
    for (const it of items) {
      if (it.bundle) bundleSet[it.bundle] = true;
    }
    const bCount = Object.keys(bundleSet).length;
    summaryHTML = '<div class="dv-stat-bar">' +
      '<span><span class="tag ok">全部已落地</span> · 共 <strong>' + esc(items.length) + '</strong> 个文件（' + esc(bCount) + ' 个 bundle）</span>' +
      '<button type="button" class="act" id="dvGotoDiagAll">查看全部落盘明细 →</button>' +
      '</div>';
  }

  let userHTML = '<div class="card"><div class="dv-sec-head"><h3>全局资产（用户平面订阅）</h3>' +
    '<div class="toolbar" style="margin:0">' +
    (dev.revoked ? '' : '<button type="button" class="pri" id="dvEditUserSubsBtn">调整全局订阅</button> ') +
    '<button type="button" class="act" id="dvNewBundleBtn">新建 bundle</button>' +
    '</div></div>';
  if (!userBundles.length) {
    userHTML += empty('还没有用户平面 bundle。');
  } else {
    userHTML += '<table><thead><tr><th>Bundle</th><th class="nowrap">订阅</th><th class="nowrap">落盘</th><th class="nowrap">密钥</th><th></th></tr></thead><tbody>';
    for (const b of userBundles) {
      const bItems = items.filter((it) => it.bundle === b.name && it.plane === 'user');
      const st = dvItemStats(bItems);
      const badge = b.subscribed ? dvRatioBadge(st, '0/0') : '<span class="tag">—</span>';
      userHTML += '<tr><td class="mono dv-bundle-cell">' + esc(b.name) +
        (b.mirror ? ' <span class="tag">第三方 · 只读</span>' : '') + '</td>' +
        '<td class="nowrap">' + dvSubIcon(b.subscribed, '已订阅', '未订阅') + '</td>' +
        '<td class="nowrap">' + badge + '</td>' +
        '<td class="nowrap">' + dvSecretCountCell(b.name, 'assets') + '</td>' +
        '<td class="nowrap"><button type="button" class="act" data-dv-open-bundle="' + esc(b.name) + '" data-dv-open-tab="assets">浏览 / 编辑</button></td></tr>';
    }
    userHTML += '</tbody></table>';
  }
  userHTML += '</div>';

  body.innerHTML = summaryHTML + renderDvHostsBar(dev, supportedHosts) + userHTML;

  const editHostsBtn = $('dvEditHostsBtn');
  if (editHostsBtn) editHostsBtn.addEventListener('click', () => dvEditDeviceHosts(dev, supportedHosts));

  const gotoIssues = $('dvGotoDiagIssues');
  if (gotoIssues) gotoIssues.addEventListener('click', () => {
    dvItemFilter = 'issues';
    dvItemPlane = 'all';
    dvSubTab = 'landing';
    renderDvMain();
  });
  const gotoAll = $('dvGotoDiagAll');
  if (gotoAll) gotoAll.addEventListener('click', () => {
    dvItemFilter = 'all';
    dvItemPlane = 'all';
    dvSubTab = 'landing';
    renderDvMain();
  });
  const editUserBtn = $('dvEditUserSubsBtn');
  if (editUserBtn) editUserBtn.addEventListener('click', () => dvEditUserSubs(dev, userBundles));
  $('dvNewBundleBtn').addEventListener('click', () => dvNewBundle());
  body.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvOpenBundle(btn.dataset.dvOpenBundle, btn.dataset.dvOpenTab || 'assets', btn.dataset.dvOpenView || 'edit', btn.dataset.dvOpenFile || '');
    });
  });
}

function renderDvProjectsTab() {
  const d = dvDetail;
  const dev = d.device;
  const body = $('dvTabBody');
  const projList = d.projects || [];
  const projBundles = d.project_bundles || [];
  const items = d.items || [];

  let projHTML = '<div class="card"><div class="dv-sec-head"><h3>设备项目与目录授权</h3>' +
    (dev.revoked ? '' : '<button type="button" class="pri" id="dvAddProjBtn">在该设备上新增项目</button>') +
    '</div>' +
    '<p class="sub" style="margin:0 0 12px">用于把专属资产投放到指定代码仓库，避免污染全局。授权目录是本机白名单开关，未经授权代理不会写入。</p>';

  if (!projList.length) {
    projHTML += empty('这台设备还没有登记项目。');
  } else {
    for (const [i, p] of projList.entries()) {
      const st = dvGrantStatus(p, dev.online);
      const pItems = items.filter((it) => it.plane === 'project' && (it.project_ids || []).includes(p.id));
      const pStats = dvItemStats(pItems);
      const ls = p.local_state || null;
      const g = p.cloud_grant || null;
      const authLabel = (ls && ls.authorized) || (g && g.mode === 'authorized') ? '调整授权范围' : '授权目录';
      let ops = '';
      if (!dev.revoked) {
        ops += '<button type="button" class="pri" data-dv-proj-act="auth" data-idx="' + i + '">' + authLabel + '</button> ';
        ops += '<button type="button" class="act" data-dv-proj-act="subs" data-idx="' + i + '">调整订阅</button> ';
        if ((ls && ls.authorized) || (g && g.mode === 'authorized')) {
          ops += '<button type="button" class="danger" data-dv-proj-act="unauth" data-idx="' + i + '">撤销授权</button> ';
        }
      }
      ops += '<button type="button" class="danger" data-dv-proj-act="del" data-idx="' + i + '">删除项目</button>';
      const bundleLinks = (p.bundles || []).length
        ? p.bundles.map((bn) => '<button type="button" class="dv-linkbtn mono" data-dv-open-bundle="' + esc(bn) + '">' + esc(bn) + '</button>').join('、')
        : '未订阅';
      projHTML += '<div class="dv-proj">' +
        '<div class="dv-proj-head"><span class="dv-proj-name">' + esc(p.name || p.id) + '</span>' +
        '<div class="dv-picker-tags"><span class="tag ' + st.cls + '">' + esc(st.label) + '</span>' +
        (pStats.total ? ' ' + dvStatsBadge(pStats) : '') + '</div></div>' +
        '<div class="mono" style="font-size:12px;color:var(--mut);word-break:break-all">' + esc(p.path) + '</div>' +
        '<div class="dv-note">云端订阅：' + bundleLinks + '</div>' +
        (st.note ? '<div class="dv-note ' + st.noteCls + '">' + esc(st.note) + '</div>' : '') +
        '<div class="toolbar">' + ops + '</div></div>';
    }
  }
  projHTML += '</div>';

  let pbHTML = '<div class="card"><div class="dv-sec-head"><h3>项目平面 Bundle（' + esc(projBundles.length) + '）</h3>' +
    '<button type="button" class="act" id="dvNewProjBundleBtn">新建 bundle</button></div>';
  if (!projBundles.length) {
    pbHTML += empty('还没有项目平面 bundle。');
  } else {
    pbHTML += '<table><thead><tr><th>Bundle</th><th class="nowrap">订阅</th><th class="nowrap">落盘</th><th class="nowrap">密钥</th><th></th></tr></thead><tbody>';
    for (const b of projBundles) {
      const bItems = items.filter((it) => it.bundle === b.name && it.plane === 'project');
      const st = dvItemStats(bItems);
      const badge = b.subscribed ? dvRatioBadge(st, '0/0') : '<span class="tag">—</span>';
      pbHTML += '<tr><td class="mono dv-bundle-cell">' + esc(b.name) +
        (b.mirror ? ' <span class="tag">第三方 · 只读</span>' : '') + '</td>' +
        '<td class="nowrap">' + dvSubIcon(b.subscribed, '有项目订阅', '未订阅') + '</td>' +
        '<td class="nowrap">' + badge + '</td>' +
        '<td class="nowrap">' + dvSecretCountCell(b.name, 'projects') + '</td>' +
        '<td class="nowrap"><button type="button" class="act" data-dv-open-bundle="' + esc(b.name) + '" data-dv-open-tab="projects">浏览 / 编辑</button></td></tr>';
    }
    pbHTML += '</tbody></table>';
  }
  pbHTML += '</div>';

  body.innerHTML = projHTML + pbHTML;

  const addProjBtn = $('dvAddProjBtn');
  if (addProjBtn) addProjBtn.addEventListener('click', () => dvAddProject(dev));
  $('dvNewProjBundleBtn').addEventListener('click', () => dvNewBundle());
  body.querySelectorAll('[data-dv-proj-act]').forEach((btn) => {
    const p = projList[Number(btn.dataset.idx)];
    btn.addEventListener('click', () => {
      const act = btn.dataset.dvProjAct;
      if (act === 'auth') dvAuthorizeProject(p, dev);
      if (act === 'subs') dvEditProjectSubs(p);
      if (act === 'unauth') dvRevokeProjectGrant(p, dev);
      if (act === 'del') dvDeleteProject(p, dev);
    });
  });
  body.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
    btn.addEventListener('click', () => dvOpenBundle(btn.dataset.dvOpenBundle, btn.dataset.dvOpenTab || 'projects', btn.dataset.dvOpenView || 'edit'));
  });
}

async function dvOpenBundle(name, returnTab, viewTab, filePath) {
  const backTab = returnTab || (dvBundleView && dvBundleView.returnTab) || dvSubTab || 'assets';
  const vTab = viewTab || (dvBundleView && dvBundleView.bundle === name ? dvBundleView.viewTab : 'edit');
  try {
    const a = await api('read_asset', { bundle: name });
    const hasFile = (p) => p === 'manifest.yaml' ? !!a.manifest : (a.files || []).some((f) => f.path === p);
    let selectedPath = '';
    if (filePath && hasFile(filePath)) {
      selectedPath = filePath;
    } else {
      const prevPath = dvBundleView && dvBundleView.bundle === name ? dvBundleView.selectedPath : '';
      if (prevPath && hasFile(prevPath)) selectedPath = prevPath;
      else if ((a.files || []).length) selectedPath = a.files[0].path;
      else if (a.manifest) selectedPath = 'manifest.yaml';
    }
    dvBundleView = {
      bundle: name,
      asset: a,
      selectedPath: selectedPath,
      returnTab: backTab,
      viewTab: vTab,
      dirty: false,
      originalText: ''
    };
    renderDvMain();
    window.scrollTo(0, 0);
  } catch (e) {
    dvBundleView = null;
    const box = $('dvWorkbench');
    if (box) {
      box.innerHTML = '<div class="card">' +
        '<div class="toolbar"><button type="button" class="act" id="dvBundleErrBack">← 返回</button></div>' +
        err('读取 bundle 失败：' + e.message) + '</div>';
      const backBtn = $('dvBundleErrBack');
      if (backBtn) backBtn.addEventListener('click', () => renderDvMain());
    }
  }
}

function dvBundleFileContent(a, path) {
  if (path === 'manifest.yaml') return decode(a.manifest);
  const f = (a.files || []).find((x) => x.path === path);
  return f ? decode(f.content) : '';
}

function renderDvBundlePage() {
  const host = $('dvBundlePageHost');
  if (!host || !dvBundleView || !dvDetail) return;
  const bv = dvBundleView;
  const a = bv.asset;
  const name = bv.bundle;
  const isMirror = !!a.mirror;
  const backLabels = {
    assets: '← 返回资产与订阅',
    projects: '← 返回项目',
    secrets: '← 返回密钥',
    landing: '← 返回落盘明细',
    overrides: '← 返回覆盖记录',
    status: '← 返回状态'
  };
  const backLabel = backLabels[bv.returnTab] || '← 返回';
  const fileCount = (a.files || []).length + (a.manifest ? 1 : 0);
  const bSecs = dvBundleSecrets(name);
  const bItems = (dvDetail.items || []).filter((it) => it.bundle === name);
  const bStats = dvItemStats(bItems);

  const barHTML = '<div class="dv-subpage-bar">' +
    '<div class="dv-subpage-title">' +
    '<button type="button" class="act" id="dvBundleBack">' + esc(backLabel) + '</button>' +
    '<h3 class="mono">' + esc(name) + '</h3>' +
    '<span class="tag">' + esc(bundleScopeLabel(a.scope)) + '</span>' +
    (isMirror ? '<span class="tag">第三方 · 只读</span>' : '') +
    (bv.dirty ? '<span class="tag warn">未保存</span>' : '') +
    '</div>' +
    '<div class="dv-filters">' +
    '<button type="button" class="act' + (bv.viewTab === 'edit' ? ' on' : '') + '" data-bv-tab="edit">文件编辑（' + esc(fileCount) + '）</button>' +
    '<button type="button" class="act' + (bv.viewTab === 'secrets' ? ' on' : '') + '" data-bv-tab="secrets">引用密钥（' + esc(bSecs.length) + '）</button>' +
    '<button type="button" class="act' + (bv.viewTab === 'landing' ? ' on' : '') + '" data-bv-tab="landing">本机落盘（' + esc(bStats.landed) + '/' + esc(bStats.total) + '）</button>' +
    '</div></div>';

  let contentHTML = '';
  if (bv.viewTab === 'landing') {
    contentHTML = renderDvBundleLandingHTML(bItems);
  } else if (bv.viewTab === 'secrets') {
    contentHTML = renderDvBundleSecretsHTML(name, bSecs);
  } else {
    const fileButtons = (a.files || []).map((f) =>
      '<button type="button" class="dv-file-btn' + (bv.selectedPath === f.path ? ' on' : '') +
      '" data-bv-file="' + esc(f.path) + '">' + esc(f.path) + '</button>'
    ).join('') + (a.manifest
      ? '<button type="button" class="dv-file-btn' + (bv.selectedPath === 'manifest.yaml' ? ' on' : '') +
        '" data-bv-file="manifest.yaml">manifest.yaml（声明）</button>'
      : '');
    const initialText = dvBundleFileContent(a, bv.selectedPath);
    bv.originalText = initialText;
    contentHTML = (isMirror ? '<div class="banner">第三方只读镜像：' + esc(a.mirror.repository) + ' @ ' + esc(a.mirror.commit) + '</div>' : '') +
      '<div class="dv-editor-grid">' +
      '<div class="dv-file-list">' +
      (isMirror ? '' : '<div class="toolbar" style="margin:0 0 8px">' +
        '<button type="button" class="act" id="dvBundleAddFile">新增文件</button>' +
        '<button type="button" class="act" id="dvBundleAddCred">新增受控文件</button>' +
        '</div>') +
      (fileButtons || empty('还没有文件')) +
      '</div>' +
      '<div class="dv-editor-pane">' +
      '<div class="dv-sec-head"><h3 class="mono" style="color:var(--txt)">' + esc(bv.selectedPath || '未选择文件') + '</h3>' +
      '<span id="dvDirtyTag">' + (bv.dirty ? '<span class="tag warn">有未保存改动</span>' : '') + '</span></div>' +
      '<textarea id="dvBundleContent" class="dv-code"' + (isMirror || !bv.selectedPath ? ' readonly' : '') + '></textarea>' +
      (isMirror || !bv.selectedPath ? '' :
        '<label for="dvBundleMsg">提交说明</label><input id="dvBundleMsg" placeholder="例如：调整配置内容">' +
        '<div class="toolbar" style="margin-top:12px"><button type="button" class="pri" id="dvBundleSave">保存并下发</button></div>') +
      '</div></div>';
  }

  host.innerHTML = barHTML + contentHTML;

  $('dvBundleBack').addEventListener('click', () => {
    dvRunWithDirtyGuard(() => {
      const targetTab = bv.returnTab || 'assets';
      dvBundleView = null;
      dvSubTab = targetTab;
      renderDvMain();
    });
  });

  host.querySelectorAll('[data-bv-tab]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const next = btn.dataset.bvTab;
      if (next === bv.viewTab) return;
      dvRunWithDirtyGuard(() => {
        bv.viewTab = next;
        renderDvBundlePage();
      });
    });
  });

  if (bv.viewTab === 'edit') {
    const ta = $('dvBundleContent');
    ta.value = bv.originalText;
    if (!isMirror && bv.selectedPath) {
      ta.addEventListener('input', () => {
        const nowDirty = ta.value !== bv.originalText;
        if (nowDirty !== bv.dirty) {
          bv.dirty = nowDirty;
          const dt = $('dvDirtyTag');
          if (dt) dt.innerHTML = bv.dirty ? '<span class="tag warn">有未保存改动</span>' : '';
        }
      });
    }
    host.querySelectorAll('[data-bv-file]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const p = btn.dataset.bvFile;
        if (p === bv.selectedPath) return;
        dvRunWithDirtyGuard(() => {
          bv.selectedPath = p;
          bv.dirty = false;
          renderDvBundlePage();
        });
      });
    });
    if (!isMirror) {
      const addF = $('dvBundleAddFile');
      if (addF) addF.addEventListener('click', () => dvAddBundleFile());
      const addC = $('dvBundleAddCred');
      if (addC) addC.addEventListener('click', () => dvAddBundleFileItem());
      const saveB = $('dvBundleSave');
      if (saveB) saveB.addEventListener('click', () => dvSaveBundleFile());
    }
  } else if (bv.viewTab === 'secrets') {
    host.querySelectorAll('[data-dv-sec-act]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const act = btn.dataset.dvSecAct;
        const sname = btn.dataset.sec;
        const notes = btn.dataset.notes || '';
        if (act === 'create') dvOpenSecretForm(sname);
        if (act === 'reveal') dvRevealSecret(sname);
        if (act === 'edit') dvEditSecret(sname, notes);
      });
    });
    host.querySelectorAll('[data-bv-jump-file]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const targetFile = btn.dataset.bvJumpFile;
        if (!targetFile) return;
        bv.selectedPath = targetFile;
        bv.viewTab = 'edit';
        bv.dirty = false;
        renderDvBundlePage();
      });
    });
    host.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
      btn.addEventListener('click', () => {
        dvOpenBundle(btn.dataset.dvOpenBundle, bv.returnTab, btn.dataset.dvOpenView || 'edit', btn.dataset.dvOpenFile || '');
      });
    });
  }
}

function renderDvBundleSecretsHTML(bundleName, bSecs) {
  let html = '<div class="card"><div class="dv-sec-head"><h3>' + esc(bundleName) + ' 引用的密钥（' + esc(bSecs.length) + '）</h3></div>' +
    '<p class="sub" style="margin:0 0 12px">引用关系由文件正文中的密钥占位符自动扫描生成。点击文件名可直接跳转编辑；下方也可创建、查看（填理由记入审计）或更新密钥值。</p>';
  if (!bSecs.length) {
    html += empty('该 bundle 当前没有引用任何密钥。');
  } else {
    html += '<table><thead><tr><th>名称</th><th>状态</th><th>引用文件（点击编辑）</th><th>说明</th><th></th></tr></thead><tbody>';
    for (const s of bSecs) {
      let badge = '';
      if (s.missing) badge = '<span class="tag bad">缺失</span>';
      else if (s.needs_rotation) badge = '<span class="tag bad">待轮换</span>';
      else if (s.delivered) badge = '<span class="tag ok">已下发</span>';
      else badge = '<span class="tag warn">未下发</span>';
      const fileItems = (s.bundle_items || []).map((fp) =>
        '<div class="dv-ref-item"><button type="button" class="dv-linkbtn mono" data-bv-jump-file="' + esc(fp) + '">' + esc(fp) + '</button></div>'
      ).join('');
      const otherRefs = s.other_refs || [];
      const otherHTML = otherRefs.length
        ? '<div class="dv-note">其他 bundle：' + otherRefs.map((r) =>
          '<button type="button" class="dv-linkbtn mono" data-dv-open-bundle="' + esc(r.bundle) +
          '" data-dv-open-view="edit" data-dv-open-file="' + esc(r.item || '') + '">' +
          esc(r.bundle + (r.item ? '/' + r.item : '')) + '</button>'
        ).join('、') + '</div>'
        : '';
      const ops = s.missing
        ? '<button type="button" class="pri" data-dv-sec-act="create" data-sec="' + esc(s.name) + '">创建</button>'
        : '<button type="button" class="act" data-dv-sec-act="reveal" data-sec="' + esc(s.name) + '">查看</button> ' +
          '<button type="button" class="act" data-dv-sec-act="edit" data-sec="' + esc(s.name) + '" data-notes="' + esc(s.notes || '') + '">改值</button>';
      html += '<tr><td class="mono">' + esc(s.name) + '</td><td class="nowrap">' + badge + '</td>' +
        '<td><div class="dv-ref-list">' + (fileItems || '—') + '</div>' + otherHTML + '</td>' +
        '<td>' + esc(s.notes || '—') + '</td>' +
        '<td class="nowrap">' + ops + '</td></tr>';
    }
    html += '</tbody></table>';
  }
  html += '</div><div id="dvPlainCard"></div>';
  return html;
}

function renderDvBundleLandingHTML(bItems) {
  if (!bItems.length) {
    return '<div class="card">' + empty('该 bundle 当前没有渲染到这台设备的文件（可能未订阅或无匹配平面）。') + '</div>';
  }
  const groups = {};
  for (const it of bItems) {
    const key = dvLogicalItemKey(it);
    if (!groups[key]) groups[key] = { key: key, kind: it.kind || 'file', name: it.name || key, items: [] };
    groups[key].items.push(it);
  }
  const keys = Object.keys(groups).sort();
  return keys.map((k) => {
    const g = groups[k];
    const st = dvItemStats(g.items);
    const open = st.issues > 0 || g.items.length <= 3 ? ' open' : '';
    const rows = g.items.map((it) => {
      const paths = (it.paths || []).map((p) => '<span class="pathline">' + esc(p) + '</span>').join('');
      return '<tr><td class="mono">' + esc(it.path || it.id) + '</td>' +
        '<td class="mono paths">' + (paths || '—') + '</td>' +
        '<td class="nowrap">' + dvStatusTag(it.status) + '</td>' +
        '<td>' + esc(it.reason || (it.applied_at ? when(it.applied_at) : '—')) + '</td></tr>';
    }).join('');
    return '<details class="dv-group"' + open + '>' +
      '<summary><span class="dv-group-title"><span class="tag">' + esc(g.kind) + '</span>' +
      '<span class="mono">' + esc(g.name) + '</span>' +
      '<span style="color:var(--mut);font-size:12px">' + esc(g.items.length) + ' 个文件</span></span>' +
      dvStatsBadge(st) + '</summary>' +
      '<div class="dv-group-body"><table><thead><tr><th>文件</th><th>落点</th><th>状态</th><th>说明 / 时间</th></tr></thead><tbody>' +
      rows + '</tbody></table></div></details>';
  }).join('');
}

function dvSecretStatusBadge(s) {
  if (s.missing) return '<span class="tag bad">缺失</span>';
  if (s.needs_rotation) return '<span class="tag bad">待轮换</span>';
  if (s.delivered) return '<span class="tag ok">已下发</span>';
  return '<span class="tag warn">未下发</span>';
}

function dvSecretOpsHTML(s) {
  if (s.missing) {
    return '<button type="button" class="pri" data-dv-sec-act="create" data-sec="' + esc(s.name) + '">创建</button>';
  }
  return '<button type="button" class="act" data-dv-sec-act="reveal" data-sec="' + esc(s.name) + '">查看</button> ' +
    '<button type="button" class="act" data-dv-sec-act="edit" data-sec="' + esc(s.name) + '" data-notes="' + esc(s.notes || '') + '">改值</button> ' +
    '<button type="button" class="danger" data-dv-sec-act="del" data-sec="' + esc(s.name) + '">删除</button>';
}

function dvSecretMatchesQuery(s, q, ctx) {
  if (!q) return true;
  const parts = [s.name || '', s.notes || ''];
  for (const r of (s.device_refs || []).concat(s.all_refs || [])) {
    parts.push(r.bundle || '', r.item || '', (r.bundle || '') + '/' + (r.item || ''));
    const projs = ctx.projByBundle[r.bundle] || [];
    for (const pn of projs) parts.push(pn);
  }
  return parts.join(' ').toLowerCase().includes(q);
}

function dvSecretOtherRefs(s) {
  const devKeys = {};
  for (const r of (s.device_refs || [])) devKeys[(r.bundle || '') + '\x00' + (r.item || '')] = true;
  return (s.all_refs || []).filter((r) => !devKeys[(r.bundle || '') + '\x00' + (r.item || '')]);
}

function renderDvSecretsByKeyHTML(groups, ctx, q) {
  const { used, otherRef, unused } = groups;
  const parts = [];

  if (dvSecFilter === 'all' || dvSecFilter === 'used' || dvSecFilter === 'issues') {
    const title = dvSecFilter === 'issues' ? '异常密钥（缺失 / 待轮换）' : '本设备已引用';
    let h = '<div class="card"><div class="dv-sec-head"><h3>' + esc(title) + '（' + esc(used.length) + '）</h3></div>';
    if (!used.length) {
      h += empty(q ? '没有匹配的本设备密钥。' : (dvSecFilter === 'issues' ? '当前没有异常密钥。' : '这台设备当前订阅的资产没有引用密钥。'));
    } else {
      h += '<table><thead><tr><th>名称</th><th>状态</th><th>引用来源（点击跳转）</th><th>说明</th><th></th></tr></thead><tbody>';
      for (const s of used) {
        const devRefs = s.device_refs || [];
        const extraRefs = dvSecretOtherRefs(s);
        let refHTML = devRefs.length
          ? '<div class="dv-ref-list">' + devRefs.map((r) => renderDvRefItemHTML(r, ctx, 'secrets', true)).join('') + '</div>'
          : '<span style="color:var(--mut)">无本设备订阅引用</span>';
        if (extraRefs.length) {
          refHTML += '<details class="dv-mini-details"><summary>另有 ' + esc(extraRefs.length) + ' 处未订阅引用</summary>' +
            '<div class="dv-ref-list">' + extraRefs.map((r) => renderDvRefItemHTML(r, ctx, 'secrets', false)).join('') + '</div></details>';
        }
        h += '<tr><td class="mono">' + esc(s.name) + '</td><td class="nowrap">' + dvSecretStatusBadge(s) + '</td>' +
          '<td>' + refHTML + '</td><td>' + esc(s.notes || '—') + '</td><td class="nowrap">' + dvSecretOpsHTML(s) + '</td></tr>';
      }
      h += '</tbody></table>';
    }
    h += '</div>';
    parts.push(h);
  }

  if ((dvSecFilter === 'all' || dvSecFilter === 'other_ref') && otherRef.length) {
    const open = (!!q || dvSecFilter === 'other_ref') ? ' open' : '';
    let h = '<details class="dv-group"' + open + '><summary><span class="dv-group-title">其他 Bundle 引用 · 本设备未订阅' +
      '<span class="tag">' + esc(otherRef.length) + ' 条</span></span></summary>' +
      '<div class="dv-group-body"><table><thead><tr><th>名称</th><th>状态</th><th>引用来源（点击跳转）</th><th>说明</th><th></th></tr></thead><tbody>';
    for (const s of otherRef) {
      const refHTML = '<div class="dv-ref-list">' + (s.all_refs || []).map((r) => renderDvRefItemHTML(r, ctx, 'secrets', false)).join('') + '</div>';
      h += '<tr><td class="mono">' + esc(s.name) + '</td><td class="nowrap">' + dvSecretStatusBadge(s) + '</td>' +
        '<td>' + refHTML + '</td><td>' + esc(s.notes || '—') + '</td><td class="nowrap">' + dvSecretOpsHTML(s) + '</td></tr>';
    }
    h += '</tbody></table></div></details>';
    parts.push(h);
  } else if (dvSecFilter === 'other_ref') {
    parts.push('<div class="card">' + empty(q ? '没有匹配的未订阅引用密钥。' : '仓库中没有仅被未订阅 Bundle 引用的密钥。') + '</div>');
  }

  if ((dvSecFilter === 'all' || dvSecFilter === 'unused') && unused.length) {
    const open = (!!q || dvSecFilter === 'unused') ? ' open' : '';
    let h = '<details class="dv-group"' + open + '><summary><span class="dv-group-title">未被任何资产引用' +
      '<span class="tag">' + esc(unused.length) + ' 条</span></span></summary>' +
      '<div class="dv-group-body"><table><thead><tr><th>名称</th><th>状态</th><th>说明</th><th></th></tr></thead><tbody>';
    for (const s of unused) {
      h += '<tr><td class="mono">' + esc(s.name) + '</td><td class="nowrap"><span class="tag">未引用</span></td>' +
        '<td>' + esc(s.notes || '—') + '</td><td class="nowrap">' + dvSecretOpsHTML(s) + '</td></tr>';
    }
    h += '</tbody></table></div></details>';
    parts.push(h);
  } else if (dvSecFilter === 'unused') {
    parts.push('<div class="card">' + empty(q ? '没有匹配的未引用密钥。' : '仓库中没有未被引用的密钥。') + '</div>');
  }

  return parts.join('');
}

function renderDvSecretsByBundleHTML(groups, ctx, q) {
  const { used, otherRef, unused } = groups;
  const visible = [];
  if (dvSecFilter === 'all' || dvSecFilter === 'used' || dvSecFilter === 'issues') {
    for (const s of used) visible.push({ s: s, isDev: true });
  }
  if (dvSecFilter === 'all' || dvSecFilter === 'other_ref') {
    for (const s of otherRef) visible.push({ s: s, isDev: false });
  }

  const byBundle = {};
  for (const entry of visible) {
    const s = entry.s;
    const refs = (s.all_refs && s.all_refs.length ? s.all_refs : (s.device_refs || []));
    const devSet = {};
    for (const r of (s.device_refs || [])) devSet[r.bundle] = true;
    const perBundle = {};
    for (const r of refs) {
      if (!r.bundle) continue;
      if (dvSecFilter === 'used' && !devSet[r.bundle]) continue;
      if (dvSecFilter === 'other_ref' && devSet[r.bundle]) continue;
      if (!perBundle[r.bundle]) perBundle[r.bundle] = [];
      if (r.item && !perBundle[r.bundle].includes(r.item)) perBundle[r.bundle].push(r.item);
    }
    for (const bn of Object.keys(perBundle)) {
      if (!byBundle[bn]) {
        const subGlobal = !!ctx.userSub[bn];
        const subProjs = ctx.projByBundle[bn] || [];
        byBundle[bn] = {
          name: bn,
          subscribed: subGlobal || subProjs.length > 0,
          subGlobal: subGlobal,
          subProjs: subProjs,
          rows: []
        };
      }
      byBundle[bn].rows.push({ s: s, items: perBundle[bn] });
    }
  }

  const names = Object.keys(byBundle).sort((a, b) => {
    if (byBundle[a].subscribed !== byBundle[b].subscribed) return byBundle[a].subscribed ? -1 : 1;
    return a.localeCompare(b);
  });

  const parts = [];
  for (const bn of names) {
    const g = byBundle[bn];
    const missingCount = g.rows.filter((x) => x.s.missing).length;
    const rotCount = g.rows.filter((x) => x.s.needs_rotation).length;
    let subTag = '';
    if (g.subGlobal && g.subProjs.length) subTag = '<span class="tag ok">已订阅 · 全局 / 项目</span>';
    else if (g.subGlobal) subTag = '<span class="tag ok">已订阅 · 全局</span>';
    else if (g.subProjs.length) subTag = '<span class="tag ok">已订阅 · 项目: ' + esc(g.subProjs.join('、')) + '</span>';
    else subTag = '<span class="tag">未订阅</span>';

    const issueTag = missingCount > 0
      ? ' <span class="tag bad">缺 ' + esc(missingCount) + '</span>'
      : (rotCount > 0 ? ' <span class="tag bad">待轮换 ' + esc(rotCount) + '</span>' : '');
    const open = (!!q || missingCount > 0 || rotCount > 0 || (g.subscribed && names.length <= 3) || names.length === 1) ? ' open' : '';
    const openBtn = dvBundleExists(bn)
      ? '<button type="button" class="act" data-dv-open-bundle="' + esc(bn) + '" data-dv-open-tab="secrets" data-dv-open-view="secrets">打开 Bundle</button>'
      : '';

    let rowsHTML = '';
    for (const r of g.rows) {
      const filesHTML = r.items.length
        ? '<div class="dv-ref-list">' + r.items.map((fp) =>
          '<div class="dv-ref-item"><button type="button" class="dv-linkbtn mono" data-dv-open-bundle="' + esc(bn) +
          '" data-dv-open-tab="secrets" data-dv-open-view="edit" data-dv-open-file="' + esc(fp) + '">' + esc(fp) + '</button></div>'
        ).join('') + '</div>'
        : '—';
      rowsHTML += '<tr><td class="mono">' + esc(r.s.name) + '</td><td class="nowrap">' + dvSecretStatusBadge(r.s) + '</td>' +
        '<td>' + filesHTML + '</td><td>' + esc(r.s.notes || '—') + '</td><td class="nowrap">' + dvSecretOpsHTML(r.s) + '</td></tr>';
    }

    parts.push('<details class="dv-group"' + open + '>' +
      '<summary><span class="dv-group-title"><span class="mono">' + esc(bn) + '</span>' + subTag +
      '<span style="color:var(--mut);font-size:12px">' + esc(g.rows.length) + ' 条密钥</span>' + issueTag + '</span>' +
      openBtn + '</summary>' +
      '<div class="dv-group-body"><table><thead><tr><th>名称</th><th>状态</th><th>引用文件（点击编辑）</th><th>说明</th><th></th></tr></thead><tbody>' +
      rowsHTML + '</tbody></table></div></details>');
  }

  if ((dvSecFilter === 'all' || dvSecFilter === 'unused') && unused.length) {
    const open = (!!q || dvSecFilter === 'unused') ? ' open' : '';
    let h = '<details class="dv-group"' + open + '><summary><span class="dv-group-title">未被任何资产引用' +
      '<span class="tag">' + esc(unused.length) + ' 条</span></span></summary>' +
      '<div class="dv-group-body"><table><thead><tr><th>名称</th><th>状态</th><th>说明</th><th></th></tr></thead><tbody>';
    for (const s of unused) {
      h += '<tr><td class="mono">' + esc(s.name) + '</td><td class="nowrap"><span class="tag">未引用</span></td>' +
        '<td>' + esc(s.notes || '—') + '</td><td class="nowrap">' + dvSecretOpsHTML(s) + '</td></tr>';
    }
    h += '</tbody></table></div></details>';
    parts.push(h);
  }

  if (!parts.length) {
    return '<div class="card">' + empty(q ? '没有匹配的引用关系。' : '当前筛选下没有引用记录。') + '</div>';
  }
  return parts.join('');
}

function renderDvSecretsBodyHTML(d, ctx) {
  const list = d.secrets || [];
  const q = (dvSecSearch || '').trim().toLowerCase();
  const filtered = list.filter((s) => dvSecretMatchesQuery(s, q, ctx));
  const used = filtered.filter((x) => x.used_by_device || x.missing);
  const issues = used.filter((x) => x.missing || x.needs_rotation);
  const otherRef = filtered.filter((x) => !x.used_by_device && !x.missing && (x.all_refs || []).length > 0);
  const unused = filtered.filter((x) => !x.used_by_device && !x.missing && !(x.all_refs || []).length);
  const groups = {
    used: dvSecFilter === 'issues' ? issues : used,
    otherRef: otherRef,
    unused: unused
  };
  if (dvSecView === 'bundle') {
    return renderDvSecretsByBundleHTML(groups, ctx, q);
  }
  return renderDvSecretsByKeyHTML(groups, ctx, q);
}

function bindDvSecretsListEvents(container) {
  if (!container) return;
  container.querySelectorAll('[data-dv-sec-act]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const act = btn.dataset.dvSecAct;
      const name = btn.dataset.sec;
      const notes = btn.dataset.notes || '';
      if (act === 'create') dvOpenSecretForm(name);
      if (act === 'reveal') dvRevealSecret(name);
      if (act === 'edit') dvEditSecret(name, notes);
      if (act === 'del') dvDeleteSecret(name);
    });
  });
  container.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
    btn.addEventListener('click', (e) => {
      e.preventDefault();
      e.stopPropagation();
      dvOpenBundle(btn.dataset.dvOpenBundle, btn.dataset.dvOpenTab || 'secrets', btn.dataset.dvOpenView || 'edit', btn.dataset.dvOpenFile || '');
    });
  });
}

function renderDvSecretsTab() {
  const d = dvDetail;
  const list = d.secrets || [];
  const ctx = dvSecretRefContext(d);
  const usedCount = list.filter((x) => x.used_by_device || x.missing).length;
  const issueCount = list.filter((x) => (x.used_by_device || x.missing) && (x.missing || x.needs_rotation)).length;
  const otherRefCount = list.filter((x) => !x.used_by_device && !x.missing && (x.all_refs || []).length > 0).length;
  const unusedCount = list.filter((x) => !x.used_by_device && !x.missing && !(x.all_refs || []).length).length;
  const body = $('dvTabBody');

  if (dvSecFilter === 'issues' && issueCount === 0) dvSecFilter = 'all';

  const filtersHTML =
    '<button type="button" class="act' + (dvSecFilter === 'all' ? ' on' : '') + '" data-dv-sec-flt="all">全部（' + esc(list.length) + '）</button>' +
    '<button type="button" class="act' + (dvSecFilter === 'used' ? ' on' : '') + '" data-dv-sec-flt="used">本设备使用（' + esc(usedCount) + '）</button>' +
    (issueCount ? '<button type="button" class="act' + (dvSecFilter === 'issues' ? ' on' : '') + '" data-dv-sec-flt="issues">异常（' + esc(issueCount) + '）</button>' : '') +
    '<button type="button" class="act' + (dvSecFilter === 'other_ref' ? ' on' : '') + '" data-dv-sec-flt="other_ref">未订阅引用（' + esc(otherRefCount) + '）</button>' +
    '<button type="button" class="act' + (dvSecFilter === 'unused' ? ' on' : '') + '" data-dv-sec-flt="unused">未引用（' + esc(unusedCount) + '）</button>';

  const viewHTML = '<div class="dv-seg" role="group" aria-label="视图切换">' +
    '<button type="button" class="' + (dvSecView === 'secret' ? 'on' : '') + '" data-dv-sec-view="secret">按密钥</button>' +
    '<button type="button" class="' + (dvSecView === 'bundle' ? 'on' : '') + '" data-dv-sec-view="bundle">按引用 Bundle</button>' +
    '</div>';

  const topHTML = '<div class="card">' +
    '<div class="dv-sec-head"><h3>密钥引用与下发</h3>' +
    '<button type="button" class="pri" id="dvAddSecretBtn">新增密钥</button></div>' +
    '<p class="sub" style="margin:0 0 12px">密钥按资产正文中的 {{secret:名称}} 占位符按需下发；点击任意引用可直接跳转对应 Bundle 文件。</p>' +
    '<div class="toolbar" style="margin-bottom:0">' +
    '<div class="dv-filters">' + filtersHTML + '</div>' +
    viewHTML +
    '<input id="dvSecSearch" class="dv-search" type="search" placeholder="搜索密钥名、说明、引用 Bundle 或文件路径" value="' + esc(dvSecSearch) + '">' +
    '</div></div>';

  body.innerHTML = topHTML + '<div id="dvSecList">' + renderDvSecretsBodyHTML(d, ctx) + '</div><div id="dvPlainCard"></div>';

  $('dvAddSecretBtn').addEventListener('click', () => dvOpenSecretForm(''));
  body.querySelectorAll('[data-dv-sec-flt]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvSecFilter = btn.dataset.dvSecFlt;
      renderDvSecretsTab();
    });
  });
  body.querySelectorAll('[data-dv-sec-view]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvSecView = btn.dataset.dvSecView;
      renderDvSecretsTab();
    });
  });
  bindDvSearch('dvSecSearch', (q) => {
    dvSecSearch = q;
    const listBox = $('dvSecList');
    if (listBox) {
      listBox.innerHTML = renderDvSecretsBodyHTML(d, ctx);
      bindDvSecretsListEvents(listBox);
    }
  });
  bindDvSecretsListEvents($('dvSecList'));
}

function dvItemCategoryMatch(it, filter) {
  if (filter === 'all') return true;
  if (filter === 'issues') return it.status !== 'landed';
  if (filter === 'cred') return it.kind === 'file' || it.kind === 'env' || !!it.secret || it.status === 'too_old';
  if (filter === 'mcp') return it.kind === 'mcp';
  if (filter === 'skill') return it.kind === 'skill';
  if (filter === 'rule') return it.kind === 'rule';
  return true;
}

function renderDvItemTableHTML(rows) {
  return '<table><thead><tr><th>文件</th><th>类型</th><th>落点</th><th>状态</th><th>说明 / 时间</th></tr></thead><tbody>' +
    rows.map((it) => {
      const paths = (it.paths || []).map((p) => '<span class="pathline">' + esc(p) + '</span>').join('');
      return '<tr><td class="mono">' + esc(it.path || it.id) + '</td>' +
        '<td class="nowrap">' + esc(it.kind || '—') + (it.secret ? ' <span class="tag warn">含密钥</span>' : '') + '</td>' +
        '<td class="mono paths">' + (paths || '—') + '</td>' +
        '<td class="nowrap">' + dvStatusTag(it.status) + '</td>' +
        '<td>' + esc(it.reason || (it.applied_at ? when(it.applied_at) : '—')) + '</td></tr>';
    }).join('') + '</tbody></table>';
}

function renderDvDiagListHTML(items) {
  const q = (dvItemSearch || '').trim().toLowerCase();
  const filtered = items.filter((it) => {
    if (!dvItemCategoryMatch(it, dvItemFilter)) return false;
    if (dvItemPlane !== 'all' && it.plane !== dvItemPlane) return false;
    if (!q) return true;
    const hay = [it.bundle, it.path, it.name, it.id, it.kind, it.reason, (it.paths || []).join(' ')].join(' ').toLowerCase();
    return hay.includes(q);
  });
  if (!filtered.length) {
    return '<div class="card">' + empty(items.length ? '当前筛选或搜索下没有匹配条目。' : '当前没有渲染到该设备的资产条目。') + '</div>';
  }
  const groups = {};
  for (const it of filtered) {
    const b = it.bundle || '（未归属）';
    if (!groups[b]) groups[b] = [];
    groups[b].push(it);
  }
  const names = Object.keys(groups).sort();
  const autoOpen = !!q || dvItemFilter === 'issues' || names.length === 1;
  const kindOrder = ['file', 'env', 'mcp', 'rule', 'skill', ''];

  return names.map((bn) => {
    const list = groups[bn];
    const st = dvItemStats(list);
    const hasUser = list.some((it) => it.plane === 'user');
    const hasProj = list.some((it) => it.plane === 'project');
    const planeTag = hasUser && hasProj ? '全局 / 项目' : (hasProj ? '项目' : (hasUser ? '全局' : ''));
    const open = autoOpen || st.issues > 0 ? ' open' : '';
    const openBtn = dvBundleExists(bn)
      ? '<button type="button" class="act" data-dv-open-bundle="' + esc(bn) + '" data-dv-open-tab="landing" data-dv-open-view="landing">打开 Bundle</button>'
      : '';

    const byKind = {};
    for (const it of list) {
      const k = kindOrder.includes(it.kind || '') ? (it.kind || '') : '';
      if (!byKind[k]) byKind[k] = [];
      byKind[k].push(it);
    }
    const presentKinds = kindOrder.filter((k) => byKind[k] && byKind[k].length);
    let innerHTML = '';
    if (presentKinds.length === 1 && list.length <= 6) {
      innerHTML = renderDvItemTableHTML(list);
    } else {
      innerHTML = presentKinds.map((k) => {
        const kList = byKind[k];
        const kSt = dvItemStats(kList);
        if (k === 'skill' && kList.length > 6) {
          const bySkill = {};
          for (const it of kList) {
            const sk = it.name || '（未命名）';
            if (!bySkill[sk]) bySkill[sk] = [];
            bySkill[sk].push(it);
          }
          const skNames = Object.keys(bySkill).sort();
          if (skNames.length >= 2) {
            return skNames.map((sk) => {
              const sList = bySkill[sk];
              const sSt = dvItemStats(sList);
              const sOpen = (!!q || sSt.issues > 0) ? ' open' : '';
              return '<details class="dv-subgroup"' + sOpen + '>' +
                '<summary><span>Skill · <span class="mono">' + esc(sk) + '</span>（' + esc(sList.length) + ' 个文件）</span>' +
                dvStatsBadge(sSt) + '</summary>' +
                '<div class="dv-subgroup-body">' + renderDvItemTableHTML(sList) + '</div></details>';
            }).join('');
          }
        }
        const kOpen = (!!q || kSt.issues > 0 || presentKinds.length === 1) ? ' open' : '';
        return '<details class="dv-subgroup"' + kOpen + '>' +
          '<summary><span>' + esc(dvKindLabel(k)) + '（' + esc(kList.length) + '）</span>' +
          dvStatsBadge(kSt) + '</summary>' +
          '<div class="dv-subgroup-body">' + renderDvItemTableHTML(kList) + '</div></details>';
      }).join('');
    }

    return '<details class="dv-group"' + open + '>' +
      '<summary><span class="dv-group-title"><span class="mono">' + esc(bn) + '</span>' +
      (planeTag ? '<span class="tag">' + esc(planeTag) + '</span>' : '') +
      '<span style="color:var(--mut);font-size:12px">' + esc(list.length) + ' 个文件</span></span>' +
      '<span style="display:flex;align-items:center;gap:8px">' + dvStatsBadge(st) + openBtn + '</span></summary>' +
      '<div class="dv-group-body">' + innerHTML + '</div></details>';
  }).join('');
}

function renderDvLandingTab() {
  const d = dvDetail;
  const items = d.items || [];
  const body = $('dvTabBody');
  const st = dvItemStats(items);
  const issuesCount = items.filter((it) => dvItemCategoryMatch(it, 'issues')).length;
  const credCount = items.filter((it) => dvItemCategoryMatch(it, 'cred')).length;
  const mcpCount = items.filter((it) => dvItemCategoryMatch(it, 'mcp')).length;
  const skillCount = items.filter((it) => dvItemCategoryMatch(it, 'skill')).length;
  const ruleCount = items.filter((it) => dvItemCategoryMatch(it, 'rule')).length;

  const summaryHTML = '<div class="dv-stat-bar">' +
    '<span>' + dvStatsBadge(st, '暂无落盘文件') +
    ' · 凭据/环境 <strong>' + esc(credCount) + '</strong>' +
    ' · MCP <strong>' + esc(mcpCount) + '</strong>' +
    ' · Skill <strong>' + esc(skillCount) + '</strong>' +
    ' · Rule <strong>' + esc(ruleCount) + '</strong></span>' +
    '</div>';

  const filtersHTML =
    '<button type="button" class="act' + (dvItemFilter === 'all' ? ' on' : '') + '" data-dv-flt="all">全部（' + esc(items.length) + '）</button>' +
    '<button type="button" class="act' + (dvItemFilter === 'issues' ? ' on' : '') + '" data-dv-flt="issues">异常与待处理（' + esc(issuesCount) + '）</button>' +
    '<button type="button" class="act' + (dvItemFilter === 'cred' ? ' on' : '') + '" data-dv-flt="cred">凭据与环境（' + esc(credCount) + '）</button>' +
    '<button type="button" class="act' + (dvItemFilter === 'mcp' ? ' on' : '') + '" data-dv-flt="mcp">MCP（' + esc(mcpCount) + '）</button>' +
    '<button type="button" class="act' + (dvItemFilter === 'skill' ? ' on' : '') + '" data-dv-flt="skill">Skill（' + esc(skillCount) + '）</button>' +
    '<button type="button" class="act' + (dvItemFilter === 'rule' ? ' on' : '') + '" data-dv-flt="rule">Rule（' + esc(ruleCount) + '）</button>';

  const planeHTML = '<select id="dvDiagPlane" class="dv-select" aria-label="按平面筛选">' +
    '<option value="all"' + (dvItemPlane === 'all' ? ' selected' : '') + '>全部平面</option>' +
    '<option value="user"' + (dvItemPlane === 'user' ? ' selected' : '') + '>用户平面</option>' +
    '<option value="project"' + (dvItemPlane === 'project' ? ' selected' : '') + '>项目平面</option>' +
    '</select>';

  const toolbarHTML = '<div class="card"><div class="toolbar" style="margin-bottom:0">' +
    '<div class="dv-filters">' + filtersHTML + '</div>' +
    planeHTML +
    '<input id="dvDiagSearch" class="dv-search" type="search" placeholder="搜索 bundle、文件名、路径或原因" value="' + esc(dvItemSearch) + '">' +
    '</div></div>';

  body.innerHTML = summaryHTML + toolbarHTML + '<div id="dvDiagList">' + renderDvDiagListHTML(items) + '</div>';

  const bindDiagLinks = (container) => {
    if (!container) return;
    container.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
        dvOpenBundle(btn.dataset.dvOpenBundle, btn.dataset.dvOpenTab || 'landing', btn.dataset.dvOpenView || 'landing', btn.dataset.dvOpenFile || '');
      });
    });
  };
  bindDiagLinks($('dvDiagList'));

  body.querySelectorAll('[data-dv-flt]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvItemFilter = btn.dataset.dvFlt;
      renderDvLandingTab();
    });
  });
  const planeSel = $('dvDiagPlane');
  if (planeSel) {
    planeSel.addEventListener('change', () => {
      dvItemPlane = planeSel.value || 'all';
      const list = $('dvDiagList');
      if (list) {
        list.innerHTML = renderDvDiagListHTML(items);
        bindDiagLinks(list);
      }
    });
  }
  bindDvSearch('dvDiagSearch', (q) => {
    dvItemSearch = q;
    const list = $('dvDiagList');
    if (list) {
      list.innerHTML = renderDvDiagListHTML(items);
      bindDiagLinks(list);
    }
  });
}

function renderDvOverridesListHTML(ovs) {
  const q = (dvOvSearch || '').trim().toLowerCase();
  const rangeMsMap = { '24h': 86400000, '7d': 7 * 86400000, '30d': 30 * 86400000 };
  const cutoff = rangeMsMap[dvOvRange] ? (Date.now() - rangeMsMap[dvOvRange]) : 0;

  const filtered = ovs.filter((x) => {
    if (cutoff) {
      const ts = Date.parse(x.detected_at || '');
      if (isNaN(ts) || ts < cutoff) return false;
    }
    if (!q) return true;
    const parsed = dvParseAssetID(x.id);
    const hay = [parsed.bundle, parsed.item, x.id, (x.paths || []).join(' ')].join(' ').toLowerCase();
    return hay.includes(q);
  });
  if (!filtered.length) {
    return '<div class="card">' + empty(ovs.length ? '当前时间范围或搜索下没有覆盖记录。' : '这台设备没有本地改动覆盖记录。') + '</div>';
  }

  const byBundle = {};
  const uniqueEntries = {};
  for (const x of filtered) {
    uniqueEntries[x.id] = true;
    const parsed = dvParseAssetID(x.id);
    const bn = parsed.bundle || '（其他）';
    if (!byBundle[bn]) {
      byBundle[bn] = { name: bn, total: 0, latestAt: '', latestTs: 0, entries: {} };
    }
    const bg = byBundle[bn];
    bg.total++;
    const ts = Date.parse(x.detected_at || '') || 0;
    if (ts >= bg.latestTs) {
      bg.latestTs = ts;
      bg.latestAt = x.detected_at || '';
    }
    if (!bg.entries[x.id]) {
      bg.entries[x.id] = { id: x.id, item: parsed.item || x.id, list: [] };
    }
    bg.entries[x.id].list.push(x);
  }

  const names = Object.keys(byBundle).sort((a, b) => byBundle[b].latestTs - byBundle[a].latestTs);
  const metaHTML = '<p class="dv-note" style="margin:0 0 10px">当前匹配 <strong>' + esc(filtered.length) + '</strong> 条记录 · 涉及 <strong>' +
    esc(Object.keys(uniqueEntries).length) + '</strong> 个条目 · <strong>' + esc(names.length) + '</strong> 个 Bundle</p>';

  const groupsHTML = names.map((bn) => {
    const bg = byBundle[bn];
    const entryKeys = Object.keys(bg.entries).sort((a, b) => {
      const ta = Date.parse(bg.entries[a].list[0].detected_at || '') || 0;
      const tb = Date.parse(bg.entries[b].list[0].detected_at || '') || 0;
      return tb - ta;
    });
    const open = (!!q || names.length === 1) ? ' open' : '';
    const openBtn = dvBundleExists(bn)
      ? '<button type="button" class="act" data-dv-open-bundle="' + esc(bn) + '" data-dv-open-tab="overrides" data-dv-open-view="edit">打开 Bundle</button>'
      : '';
    const rowsHTML = entryKeys.map((ek) => {
      const eg = bg.entries[ek];
      const latest = eg.list[0];
      const count = eg.list.length;
      const latestPaths = (latest.paths || []).map((p) => '<span class="pathline">' + esc(p) + '</span>').join('');
      let entryHTML = dvBundleExists(bn) && eg.item
        ? '<button type="button" class="dv-linkbtn mono" data-dv-open-bundle="' + esc(bn) +
          '" data-dv-open-tab="overrides" data-dv-open-view="edit" data-dv-open-file="' + esc(eg.item) + '">' + esc(eg.item) + '</button>'
        : '<span class="mono">' + esc(eg.item) + '</span>';
      if (count > 1) {
        entryHTML += '<details class="dv-mini-details"><summary>展开全部 ' + esc(count) + ' 次记录</summary>' +
          eg.list.map((occ) => '<div class="dv-ref-item"><span class="nowrap">' + esc(when(occ.detected_at)) +
            '</span><span class="mono paths">' + esc((occ.paths || []).join(', ')) + '</span></div>').join('') +
          '</details>';
      }
      return '<tr><td>' + entryHTML + '</td>' +
        '<td class="nowrap"><span class="tag' + (count >= 5 ? ' warn' : '') + '">×' + esc(count) + '</span></td>' +
        '<td class="mono paths">' + (latestPaths || '—') + '</td>' +
        '<td class="nowrap">' + esc(when(latest.detected_at)) + '</td></tr>';
    }).join('');
    return '<details class="dv-group"' + open + '>' +
      '<summary><span class="dv-group-title"><span class="mono">' + esc(bn) + '</span>' +
      '<span class="tag">' + esc(bg.total) + ' 次</span>' +
      '<span style="color:var(--mut);font-size:12px">' + esc(entryKeys.length) + ' 个条目 · 最近 ' + esc(when(bg.latestAt)) + '</span></span>' +
      openBtn + '</summary>' +
      '<div class="dv-group-body"><table><thead><tr><th>条目</th><th class="nowrap">次数</th><th>最近落点</th><th class="nowrap">最近发现</th></tr></thead><tbody>' +
      rowsHTML + '</tbody></table></div></details>';
  }).join('');

  return metaHTML + groupsHTML;
}

function renderDvOverridesTab() {
  const ovs = (dvDetail && dvDetail.overrides) || [];
  const body = $('dvTabBody');

  const rangesHTML =
    '<button type="button" class="act' + (dvOvRange === 'all' ? ' on' : '') + '" data-dv-ov-range="all">全部</button>' +
    '<button type="button" class="act' + (dvOvRange === '24h' ? ' on' : '') + '" data-dv-ov-range="24h">近 24 小时</button>' +
    '<button type="button" class="act' + (dvOvRange === '7d' ? ' on' : '') + '" data-dv-ov-range="7d">近 7 天</button>' +
    '<button type="button" class="act' + (dvOvRange === '30d' ? ' on' : '') + '" data-dv-ov-range="30d">近 30 天</button>';

  body.innerHTML = '<div class="card"><div class="dv-sec-head"><h3>本地改动覆盖记录（' + esc(ovs.length) + '）</h3></div>' +
    '<p class="sub" style="margin:0 0 12px">本机托管文件被手动修改后，代理会自动覆盖回云端基线并记录于此（云端每台设备最多保留最近 200 条）。</p>' +
    '<div class="toolbar" style="margin-bottom:0">' +
    '<div class="dv-filters">' + rangesHTML + '</div>' +
    '<input id="dvOvSearch" class="dv-search" type="search" placeholder="搜索 bundle、条目路径或落点" value="' + esc(dvOvSearch) + '">' +
    '</div></div>' +
    '<div id="dvOvList">' + renderDvOverridesListHTML(ovs) + '</div>';

  const bindOvLinks = (container) => {
    if (!container) return;
    container.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
        dvOpenBundle(btn.dataset.dvOpenBundle, btn.dataset.dvOpenTab || 'overrides', btn.dataset.dvOpenView || 'edit', btn.dataset.dvOpenFile || '');
      });
    });
  };
  bindOvLinks($('dvOvList'));

  body.querySelectorAll('[data-dv-ov-range]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvOvRange = btn.dataset.dvOvRange;
      renderDvOverridesTab();
    });
  });
  bindDvSearch('dvOvSearch', (q) => {
    dvOvSearch = q;
    const list = $('dvOvList');
    if (list) {
      list.innerHTML = renderDvOverridesListHTML(ovs);
      bindOvLinks(list);
    }
  });
}

function renderDvStatusTab() {
  const d = dvDetail;
  const dev = d.device;
  const isLocal = dvLocalID && dev.id === dvLocalID;
  const body = $('dvTabBody');

  let alertsHTML = '';
  if ((d.render_alerts || []).length) {
    alertsHTML = '<div class="card"><h3 class="bad">渲染告警（' + esc(d.render_alerts.length) + '）</h3>' +
      d.render_alerts.map((a) => {
        const parsed = dvParseAssetID(String(a).split('：')[0]);
        let bundle = parsed.bundle;
        if (!bundle && String(a).startsWith('bundle:')) {
          bundle = String(a).slice(7).split('：')[0];
        }
        const btn = dvBundleExists(bundle)
          ? '<button type="button" class="act" data-dv-open-bundle="' + esc(bundle) + '" data-dv-open-tab="status" data-dv-open-view="edit">查看 Bundle</button>'
          : '';
        return '<div class="row"><span class="v bad" style="text-align:left">' + esc(a) + '</span>' + btn + '</div>';
      }).join('') +
      '</div>';
  }

  const info = '<div class="card"><h3>设备基础信息</h3>' +
    row('设备 ID', dev.id) +
    row('平台', (dev.os || '?') + ' / ' + (dev.arch || '?')) +
    row('最近在线', when(dev.last_seen)) +
    row('登记时间', when(dev.registered_at)) +
    row('证书到期', when(dev.cert_not_after)) +
    row('用户主目录', dev.home_dir || '尚未上报') +
    row('支持额外落点根', (dev.roots || []).join('、') || '无') +
    '</div>';

  let localHTML = '';
  if (isLocal && dvLocalStatus) {
    const ls = dvLocalStatus;
    localHTML = '<div class="card"><h3>本机代理状态</h3>' +
      row('服务地址', ls.server_url) +
      row('监听地址', ls.http_addr) +
      row('云端版本', ls.server_version) +
      row('最近同步', when(ls.last_sync)) +
      row('CA 状态', ls.ca_state || '—', ls.ca_state === 'ready' ? 'ok' : 'warn') +
      row('自动更新检查间隔', ls.update_interval_sec ? ls.update_interval_sec + ' 秒' : '—') +
      row('日志路径', ls.log_path || '—') +
      (ls.last_error ? row('最近错误', ls.last_error, 'bad') : '') +
      '</div>';
  }

  const items = d.items || [];
  const itemStats = dvItemStats(items);
  const ovCount = (d.overrides || []).length;
  const linksHTML = '<div class="dv-stat-bar">' +
    '<span>落盘文件：' + dvStatsBadge(itemStats, '0/0') + ' · 覆盖记录：<strong>' + esc(ovCount) + '</strong> 条</span>' +
    '<div class="toolbar" style="margin:0">' +
    '<button type="button" class="act" id="dvStatusGotoLanding">查看落盘明细 →</button>' +
    '<button type="button" class="act" id="dvStatusGotoOverrides">查看覆盖记录 →</button>' +
    '</div></div>';

  body.innerHTML = alertsHTML + info + localHTML + linksHTML;

  body.querySelectorAll('[data-dv-open-bundle]').forEach((btn) => {
    btn.addEventListener('click', () => {
      dvOpenBundle(btn.dataset.dvOpenBundle, btn.dataset.dvOpenTab || 'status', btn.dataset.dvOpenView || 'edit', btn.dataset.dvOpenFile || '');
    });
  });
  const toLanding = $('dvStatusGotoLanding');
  if (toLanding) toLanding.addEventListener('click', () => { dvSubTab = 'landing'; renderDvMain(); });
  const toOv = $('dvStatusGotoOverrides');
  if (toOv) toOv.addEventListener('click', () => { dvSubTab = 'overrides'; renderDvMain(); });
}

// ---------- 设备视角写操作（全部经过 confirmDo 二次确认） ----------

function dvRenameDevice(dev) {
  confirmDo('重命名设备', '修改设备 ' + dev.id + ' 的显示名称。', async () => {
    const name = ($('cfDvName').value || '').trim();
    if (!name) throw new Error('设备名不能为空');
    await api('rename_device', { device_id: dev.id, name: name });
    await loadDvDetail(dev.id, false);
  }, {
    okText: '保存',
    extraHTML: '<label for="cfDvName">新名称</label><input id="cfDvName" value="' + esc(dev.name || '') + '">'
  });
}

function dvSetDeviceKind(dev) {
  const next = dev.kind === 'mine' ? 'receiver' : 'mine';
  const text = next === 'mine' ? '我的设备' : '只接收设备';
  confirmDo('修改设备类型', '把「' + (dev.name || dev.id) + '」改为' + text + '？', async () => {
    await api('set_device_kind', { device_id: dev.id, kind: next });
    await loadDvDetail(dev.id, false);
  });
}

function dvRevokeDevice(dev) {
  confirmDo('吊销设备', '吊销「' + (dev.name || dev.id) + '」后立即生效，不可撤销。它曾拿到过的密钥会进入轮换清单。', async () => {
    await api('revoke_device', { device_id: dev.id, reason: '在设备视角吊销' });
    await loadDeviceView(true);
  }, { danger: true, okText: '吊销' });
}

function dvEditUserSubs(dev, userBundles) {
  const all = (userBundles || []).map((b) => b.name);
  if (!all.length) return;
  let extra = '<label>勾选「' + esc(dev.name || dev.id) + '」要订阅的全局 bundle</label>';
  for (const b of userBundles) {
    extra += '<div class="row"><span class="k mono">' + esc(b.name) + '</span>' +
      '<input type="checkbox" id="dvSub-' + esc(b.name) + '"' + (b.subscribed ? ' checked' : '') + ' style="width:auto"></div>';
  }
  confirmDo('调整全局订阅', '取消订阅会在设备下次同步时清理未被修改的托管副本。', async () => {
    const picked = all.filter((n) => $('dvSub-' + n).checked);
    await api('set_subscriptions', { device_id: dev.id, bundles: picked });
    await loadDvDetail(dev.id, false);
  }, { okText: '保存', extraHTML: extra });
}

function dvEditDeviceHosts(dev, supportedHosts) {
  const hosts = supportedHosts || [];
  if (!hosts.length) return;
  const disabledSet = {};
  for (const h of (dev.disabled_hosts || [])) disabledSet[h] = true;
  let extra = '<label>勾选「' + esc(dev.name || dev.id) + '」要启用的内置 IDE（取消勾选即关闭）</label>';
  for (const h of hosts) {
    extra += '<div class="row"><span class="k">' + esc(h.label || h.name) +
      ' <span class="mono" style="color:var(--mut);font-size:12px">' + esc(h.name) + '</span></span>' +
      '<input type="checkbox" id="dvHost-' + esc(h.name) + '"' + (disabledSet[h.name] ? '' : ' checked') + ' style="width:auto"></div>';
  }
  confirmDo('管理设备启用的 IDE',
    '取消勾选后，目标设备会在下次对账时自动安全清理该 IDE 下未被修改的 Dec 托管副本（不动用户自有文件），并移除 dec_vault MCP 条目。未来新增的内置 IDE 默认启用。',
    async () => {
      const disabled = hosts.filter((h) => !$('dvHost-' + h.name).checked).map((h) => h.name);
      await api('set_device_hosts', { device_id: dev.id, disabled_hosts: disabled });
      dvScheduleFollowUp(dev.id);
      await loadDvDetail(dev.id, false);
    }, { okText: '保存', extraHTML: extra });
}

function dvNewBundle() {
  confirmDo('新建 bundle', '新建后将进入二级详情页编辑文件。', async () => {
    const name = ($('cfDvBundleName').value || '').trim();
    const scope = $('cfDvBundleScope').value;
    if (!name) throw new Error('名称不能为空');
    if (!scope) throw new Error('请选择分发平面');
    await api('write_asset', {
      bundle: name,
      scope: scope,
      items: [],
      manifest: encode('name: ' + name + '\nitems: []\n'),
      message: '新建 bundle ' + name
    });
    const backTab = scope === 'project' ? 'projects' : 'assets';
    await loadDvDetail(dvSelectedID, false);
    await dvOpenBundle(name, backTab, 'edit');
  }, {
    okText: '创建',
    extraHTML: '<label for="cfDvBundleName">bundle 名</label><input id="cfDvBundleName" placeholder="例如 work-skills">' +
      bundleScopeSelect('cfDvBundleScope', '')
  });
}

function dvAddBundleFile() {
  if (!dvBundleView) return;
  confirmDo('新增文件', '添加后点「保存并下发」才会写入云端。', async () => {
    const p = ($('cfDvNewPath').value || '').trim();
    if (!p) throw new Error('路径不能为空');
    if ((dvBundleView.asset.files || []).some((f) => f.path === p)) throw new Error('这个路径已经存在');
    dvBundleView.asset.files = (dvBundleView.asset.files || []).concat([{ path: p, content: '' }]);
    dvBundleView.selectedPath = p;
    dvBundleView.dirty = true;
    renderDvBundlePage();
  }, {
    okText: '添加',
    extraHTML: '<label for="cfDvNewPath">文件路径</label><input id="cfDvNewPath" placeholder="例如 demo/SKILL.md">'
  });
}

function dvAddBundleFileItem() {
  if (!dvBundleView) return;
  const a = dvBundleView.asset;
  const bundle = dvBundleView.bundle;
  const backTab = dvBundleView.returnTab;
  confirmDo('新增受控文件', '含密钥的文件只写密钥名占位符，明文放在密钥页。写入会立刻下发。', async () => {
    const root = $('cfDvFiRoot').value;
    const target = ($('cfDvFiTarget').value || '').trim();
    const secret = ($('cfDvFiSecret').value || '').trim();
    const content = $('cfDvFiContent').value || '';
    if (!target) throw new Error('目标路径不能为空');
    if (!secret && !content) throw new Error('需要填密钥名或内容');
    const name = (root + '-' + target).toLowerCase().replace(/[^a-z0-9._-]+/g, '-').slice(0, 64);
    const path = 'files/' + root + '/' + target;
    if ((a.files || []).some((f) => f.path === path)) throw new Error('这个落点已经存在');
    let manifest = decode(a.manifest) || ('name: ' + bundle + '\nitems: []\n');
    manifest = manifest.replace(/^items:\s*\[\]\s*$/m, 'items:');
    if (!/\n$/.test(manifest)) manifest += '\n';
    const plane = root === 'secrets' ? 'project' : 'user';
    manifest += '  - kind: file\n    path: ' + path + '\n    name: ' + name +
      '\n    planes: [' + plane + ']\n    root: ' + root + '\n    target: ' + target + '\n' +
      (root === 'ssh' && target === 'config' ? '    format: managed_block\n' : '');
    const files = (a.files || []).map((f) => ({ path: f.path, content: f.content, executable: !!f.executable }));
    files.push({ path: path, content: encode(secret ? '{{secret:' + secret + '}}' : content) });
    await api('write_asset', {
      bundle: bundle,
      items: files,
      manifest: encode(manifest),
      message: '设备视角新增受控文件 ' + root + '/' + target
    });
    dvBundleView.dirty = false;
    await dvOpenBundle(bundle, backTab, 'edit');
    await loadDvDetail(dvSelectedID, true);
  }, {
    okText: '写入并下发',
    extraHTML: '<label for="cfDvFiRoot">落点根</label><select id="cfDvFiRoot"><option value="ssh">ssh（~/.ssh）</option>' +
      '<option value="files">files（~/.dec/files）</option><option value="secrets">secrets（项目 .secrets）</option></select>' +
      '<label for="cfDvFiTarget">目标路径</label><input id="cfDvFiTarget" placeholder="例如 dec_github 或 token.json">' +
      '<label for="cfDvFiSecret">密钥名（可选）</label><input id="cfDvFiSecret" placeholder="例如 ssh-dec-github">' +
      '<label for="cfDvFiContent">内容（不含密钥时填）</label><textarea id="cfDvFiContent"></textarea>'
  });
}

function dvSaveBundleFile() {
  if (!dvBundleView) return;
  const bundle = dvBundleView.bundle;
  const a = dvBundleView.asset;
  const backTab = dvBundleView.returnTab;
  const path = dvBundleView.selectedPath;
  const text = $('dvBundleContent').value;
  const msg = ($('dvBundleMsg').value || '').trim();
  const files = (a.files || []).map((f) => ({
    path: f.path,
    content: f.path === path ? encode(text) : f.content,
    executable: !!f.executable
  }));
  if (!files.some((f) => f.path === path) && path !== 'manifest.yaml') {
    files.push({ path: path, content: encode(text) });
  }
  const manifestRaw = path === 'manifest.yaml' ? (text ? encode(text) : '') : (a.manifest || '');
  confirmDo('写入资产', '把 ' + bundle + ' / ' + path + ' 写回云端并立即下发？', async () => {
    await api('write_asset', {
      bundle: bundle,
      items: files,
      manifest: manifestRaw || null,
      message: msg || ('设备视角修改 ' + path)
    });
    dvBundleView.dirty = false;
    await dvOpenBundle(bundle, backTab, 'edit');
    await loadDvDetail(dvSelectedID, true);
  }, { okText: '写入并下发' });
}

function dvAddProject(dev) {
  const projBundles = (dvDetail && dvDetail.project_bundles) || [];
  const bundleBoxes = projBundles.length
    ? projBundles.map((b, i) => '<div class="row"><label for="cfDvPB-' + i + '">' + esc(b.name) +
      '</label><input type="checkbox" id="cfDvPB-' + i + '" value="' + esc(b.name) + '" style="width:auto"></div>').join('')
    : '<p class="sub" style="margin:4px 0">暂无项目平面 bundle，可稍后订阅。</p>';
  confirmDo('在该设备上新增项目', '为「' + (dev.name || dev.id) + '」登记项目，并可同时远程下发目录授权。', async () => {
    const name = ($('cfDvProjName').value || '').trim();
    const path = ($('cfDvProjPath').value || '').trim();
    if (!name || !path) throw new Error('项目名和绝对路径都必须填写');
    const authMode = $('cfDvProjAuth').value;
    const picked = [];
    for (const [i, b] of projBundles.entries()) {
      const box = $('cfDvPB-' + i);
      if (box && box.checked) picked.push(b.name);
    }
    const created = await api('put_project', { device_id: dev.id, name: name, path: path, bundles: picked });
    if (authMode !== 'none' && created && created.id) {
      const extScope = authMode === 'skills' ? 'skills' : authMode === 'documents' ? 'skills-and-rules' : '';
      await api('set_project_grant', { project_id: created.id, mode: 'authorized', external_scope: extScope });
      dvScheduleFollowUp(dev.id);
    }
    await loadDvDetail(dev.id, false);
  }, {
    okText: '创建项目',
    extraHTML: '<label for="cfDvProjName">项目名</label><input id="cfDvProjName" placeholder="例如 my-app">' +
      '<label for="cfDvProjPath">目标设备上的绝对路径</label><input id="cfDvProjPath" placeholder="例如 /Users/me/workspace/my-app 或 D:/code/my-app">' +
      '<label for="cfDvProjAuth">目录授权（可立即远程下发）</label><select id="cfDvProjAuth">' +
      '<option value="home">主目录内（直接授权）</option>' +
      '<option value="skills">主目录外 · 仅 Skill 文档</option>' +
      '<option value="documents">主目录外 · Skill 和 Rule 文档</option>' +
      '<option value="none">暂不授权</option></select>' +
      '<label>项目平面订阅</label>' + bundleBoxes
  });
}

function dvAuthorizeProject(p, dev) {
  const outside = dvLooksOutsideHome(p.path, dev.home_dir);
  const curScope = (p.cloud_grant && p.cloud_grant.external_scope) || (p.local_state && p.local_state.external_scope) || '';
  const hint = outside === true ? '检测到路径在设备主目录外，请选择允许同步的文档范围。' :
    outside === false ? '检测到路径位于设备主目录内，选择「主目录内」即可直接授权。' :
    '目标设备尚未上报主目录；如路径在主目录外，请显式选择文档范围。';
  confirmDo('远程授权项目目录', '为「' + (dev.name || dev.id) + '」授权目录 ' + p.path + '。目标设备代理校验通过后会自动生效。' + hint, async () => {
    const scope = $('cfDvGrantScope').value;
    await api('set_project_grant', { project_id: p.id, mode: 'authorized', external_scope: scope });
    dvScheduleFollowUp(dev.id);
    await loadDvDetail(dev.id, false);
  }, {
    okText: '下发授权',
    extraHTML: '<label for="cfDvGrantScope">授权范围</label><select id="cfDvGrantScope">' +
      '<option value="">主目录内（完整项目资产）</option>' +
      '<option value="skills">主目录外 · 仅 Skill 文档</option>' +
      '<option value="skills-and-rules">主目录外 · Skill 和 Rule 文档</option></select>'
  });
  if (curScope) $('cfDvGrantScope').value = curScope;
}

function dvRevokeProjectGrant(p, dev) {
  confirmDo('撤销项目目录授权', '向「' + (dev.name || dev.id) + '」下发撤销指令，停止同步 ' + p.path + '。云端项目和订阅保留，已落地文件保留。', async () => {
    await api('set_project_grant', { project_id: p.id, mode: 'revoked' });
    dvScheduleFollowUp(dev.id);
    await loadDvDetail(dev.id, false);
  }, { danger: true, okText: '撤销授权' });
}

function dvEditProjectSubs(p) {
  const projBundles = (dvDetail && dvDetail.project_bundles) || [];
  const cur = p.bundles || [];
  const choices = [...new Set([...projBundles.map((b) => b.name), ...cur])];
  const extra = choices.length
    ? choices.map((name, i) => '<div class="row"><label for="cfDvPS-' + i + '">' + esc(name) +
      '</label><input type="checkbox" id="cfDvPS-' + i + '"' + (cur.includes(name) ? ' checked' : '') + ' style="width:auto"></div>').join('')
    : empty('暂无项目平面 bundle。');
  confirmDo('调整项目订阅', '只影响项目「' + (p.name || p.id) + '」的订阅。', async () => {
    const picked = choices.filter((_, i) => $('cfDvPS-' + i).checked);
    await api('put_project', { id: p.id, device_id: p.device_id, name: p.name, path: p.path, bundles: picked });
    await loadDvDetail(p.device_id, false);
  }, { okText: '保存', extraHTML: '<label>项目平面 bundle</label>' + extra });
}

function dvDeleteProject(p, dev) {
  confirmDo('删除云端项目', '删除项目「' + (p.name || p.id) + '」及其云端订阅。', async () => {
    await api('delete_project', { id: p.id });
    await loadDvDetail(dev.id, false);
  }, { danger: true, okText: '删除' });
}

function dvRevealSecret(name) {
  confirmDo('查看密钥明文', '读取 ' + name + ' 的明文会记入审计日志。', async () => {
    const reason = ($('cfDvReason').value || '').trim();
    if (!reason) throw new Error('必须填写查看理由');
    const r = await api('read_secret', { name: name, reason: reason });
    const box = $('dvPlainCard');
    if (box) {
      box.innerHTML = '<div class="card"><h3>' + esc(name) + ' 的明文</h3>' +
        '<div class="row"><span class="k">值</span><span class="v">' + esc(r.value) + '</span></div>' +
        '<div class="row"><span class="k">理由</span><span class="v">' + esc(reason) + '</span></div>' +
        '<div class="toolbar" style="margin-top:12px"><button type="button" class="act" id="dvPlainClose">收起</button></div></div>';
      $('dvPlainClose').addEventListener('click', () => { box.innerHTML = ''; });
    }
  }, {
    okText: '查看',
    extraHTML: '<label for="cfDvReason">查看理由（记入审计）</label><input id="cfDvReason" placeholder="例如：排查线上凭据">'
  });
}

function dvOpenSecretForm(presetName) {
  confirmDo(presetName ? '创建缺失密钥' : '新增密钥', '明文写入后立刻加密，引用它的在线设备会立即重渲染。', async () => {
    const name = ($('cfDvSecName').value || '').trim();
    const val = $('cfDvSecVal').value;
    if (!name) throw new Error('名称不能为空');
    if (!val) throw new Error('值不能为空');
    await api('put_secret', { name: name, value: val, notes: ($('cfDvSecNotes').value || '').trim() });
    await loadDvDetail(dvSelectedID, false);
  }, {
    okText: '写入并下发',
    extraHTML: '<label for="cfDvSecName">名称</label><input id="cfDvSecName" value="' + esc(presetName || '') + '" placeholder="例如 github-token">' +
      '<label for="cfDvSecVal">值</label><textarea id="cfDvSecVal"></textarea>' +
      '<label for="cfDvSecNotes">说明（不含明文）</label><input id="cfDvSecNotes">'
  });
}

function dvEditSecret(name, notes) {
  confirmDo('修改密钥', '更新 ' + name + ' 的值并推送到引用它的设备。', async () => {
    const val = $('cfDvSecNewVal').value;
    if (!val) throw new Error('新值不能为空');
    await api('put_secret', { name: name, value: val, notes: notes, message: ($('cfDvSecMsg').value || '').trim() });
    await loadDvDetail(dvSelectedID, false);
  }, {
    okText: '写入并下发',
    extraHTML: '<label for="cfDvSecNewVal">新值</label><textarea id="cfDvSecNewVal"></textarea>' +
      '<label for="cfDvSecMsg">提交说明</label><input id="cfDvSecMsg" placeholder="例如：轮换 token">'
  });
}

function dvDeleteSecret(name) {
  confirmDo('删除密钥', '删除 ' + name + '。如仍被资产引用，删除会被拒绝。', async () => {
    await api('delete_secret', { name: name, message: '设备视角删除' });
    await loadDvDetail(dvSelectedID, false);
  }, { danger: true, okText: '删除' });
}

// ---------- 启动 ----------

document.querySelectorAll('#nav button').forEach((b) => {
  b.addEventListener('click', () => show(b.dataset.page));
});
$('assetFile').addEventListener('change', showAssetFile);

const projectLink = new URLSearchParams(location.hash.slice(1));
const proposal = { id: projectLink.get('project_id'), path: projectLink.get('project_path') };
if (proposal.id && proposal.path) {
  show('projects');
  const review = $('reviewLocalProject');
  review.hidden = false;
  review.addEventListener('click', () => addLocalProject(proposal));
} else {
  show('overview');
}
refreshConn();
setInterval(() => {
  // 连接状态属于整个页面（右上角常驻），不能只在概览页才更新。
  refreshConn();
  if ($('page-overview').classList.contains('on')) loadOverview();
}, 10000);
`
