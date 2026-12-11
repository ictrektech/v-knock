'use strict';

const appID = 'com.ictrek.v-knock';
const byID = (id) => document.getElementById(id);
let locale = navigator.language.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en';
const tr = (cn, en) => locale === 'zh-CN' ? cn : en;

const strings = {
  'about-button': ['关于','About'], 'about-title': ['关于 V-Knock','About V-Knock'],
  'about-version-label': ['版本','Version'], 'about-image-label': ['应用镜像','App image'],
  'about-close': ['关闭','Close'],
  title: ['远程协助', 'Remote support'], intro: ['发起限时协助，或处理开发者提出的接入请求。', 'Request timed support or review a developer’s offer.'],
  'uuid-label': ['本机 UUID', 'Device UUID'],
  'incoming-title': ['待批准','Awaiting approval'], 'start-title': ['请求开发者协助','Request support'],
  'start-button': ['发起协助','Request support'], 'history-title': ['本机协助记录','Support history on this device'],
  'advanced-title': ['高级设置','Advanced settings'], 'server-label': ['新中继地址','New relay address'],
  'port-label': ['端口','Port'], 'relay-token-label': ['新中继令牌','New relay token'],
  'relay-save': ['保存新配置','Save replacement'], 'relay-reset': ['恢复默认','Restore default'],
  'access-notice': ['协助期间将允许通过 vos_support 使用管理员权限。','During support, the vos_support SSH account has administrator privileges.'],
  'declined-notice': ['最近一次协助请求已被开发者拒绝。可以再次发起。','A developer declined your latest support request. You can request support again.'],
  'api-title': ['API 与使用说明','API and help'],
  'summary-incoming': ['待批准','Awaiting approval'], 'summary-active': ['未结束','Open sessions'],
  'active-title': ['当前协助','Open sessions'],
  'duration-label': ['工作时长','Work duration'],
  'unit-min': ['分钟','Minutes'], 'unit-hour': ['小时','Hours'],
  'custom-duration-label': ['自定义时长','Custom duration'],
  'start-help': ['选定工作时长后发起，开发者接单时开始计时。','Choose a work duration. The timer begins when a developer claims your request.'],
  'api-reference': ['客户选择工作时长并发起后，把本机 UUID 和六位配对码告知开发者。开发者验证配对码并提交公钥接单后开始计时。对方拒绝时页面会提示，也可以再次发起。已建立的会话会重试短暂的控制接口故障，授权时间仍按原计划结束。支持恢复的受管中继会返回 reconnecting 状态，设备恢复后使用原来的两个端口。resume_supported 为 true 时表示支持此功能。受管中继升级时，已批准的会话保留原中继。会话响应的 relay_port 是可选的 FRP 连接端口（1–65535），应用会据此连接，无须填写。收到开发者主动请求时，核对配对码和工作时长后批准。设备写入公钥时开始计时。\n在 VOS 应用路径下，管理员可用应用 OAuth Bearer 调用 GET api/knock/sessions、GET api/knock/history（本机已结束的记录）、POST api/knock/sessions/start-ssh（duration_minutes 为正整数分钟）、POST api/knock/sessions/{id}/{approve-ssh|deny|end}。高级中继通过 GET/POST/DELETE api/knock/relay 管理。', 'Choose a work duration and request support, then share the local device UUID and six-digit code with the developer. Access time begins when they verify the code and claim the request with their public key. If the request is declined, the app shows the result and you can try again. Established sessions retry brief control API failures within the original authorized period. A resumable managed relay reports reconnecting while this device is offline. When resume_supported is true, both original ports are restored after reconnecting. Managed relay upgrades keep approved sessions on their assigned relay. The optional session field relay_port (1–65535) is the FRP connection port. The app uses it automatically. For incoming offers, verify the pairing code and requested duration before approval. Access time begins when the device installs the key.\nUnder the VOS app URL, use an admin application OAuth bearer on GET api/knock/sessions, GET api/knock/history (local completed sessions), POST api/knock/sessions/start-ssh (duration_minutes: positive whole minutes), and POST api/knock/sessions/{id}/{approve-ssh|deny|end}. Manage advanced relay settings via GET/POST/DELETE api/knock/relay.'],
};

byID('about-button').addEventListener('click', async () => {
  byID('about').showModal();
  try {
    const response = await fetch('./about.json', {cache:'no-store'});
    if (!response.ok) throw new Error('about');
    const info = await response.json();
    byID('about-version').textContent = info.version || tr('开发版', 'Development');
    byID('about-image').textContent = info.image || tr('原生二进制', 'Native executable');
  } catch {
    byID('about-version').textContent = tr('无法读取构建信息。', 'Build information is unavailable.');
    byID('about-image').textContent = '';
  }
});
const states = {
  pending: ['等待开发者接单','Waiting for a developer'], requested: ['等待您批准','Waiting for your approval'],
  approved: ['设备正在准备','Preparing connection'], ready: ['协助进行中','Support in progress'],
  reconnecting: ['等待设备重连','Waiting for the device to reconnect'],
  denied: ['已拒绝','Declined'], ended: ['已结束','Ended'], expired: ['已超时','Expired'],
};
let sessions = [];
let history = [];
let loaded = false;
let historyLoaded = false;
let offline = false;
let token = '';
let tokenExpiry = 0;
let authorizing;
let refreshing = false;
const acting = new Set();
let renderedSessions = '';
let relayMode;
let notice;
let actionNotice = false;
let hostSetupRequired = false;
let accessMode = '';
let hostAccount = '';

function accessAccount() {
  return accessMode === 'host_account' ? (hostAccount || 'ictrek') : 'vos_support';
}
function renderAccessNotice() {
  byID('access-notice').textContent = accessMode === 'host_account'
    ? tr('协助期间将允许通过内置账号 ' + accessAccount() + ' 使用管理员权限。',
          'During support, the built-in ' + accessAccount() + ' account has administrator privileges.')
    : tr('协助期间将允许通过 vos_support 使用管理员权限。',
          'During support, the vos_support SSH account has administrator privileges.');
}
function renderLanguage() {
  document.documentElement.lang = locale;
  for (const [id, values] of Object.entries(strings)) byID(id).textContent = tr(...values);
  renderAccessNotice();
  byID('duration-unit').setAttribute('aria-label',tr('时间单位','Time unit'));
  byID('message').textContent = notice ? tr(...notice) : '';
  byID('message').hidden = !notice;
  if (relayMode !== undefined) {
    byID('relay-mode').textContent = relayMode === 'custom' ? tr('正在使用自定义中继。','Custom relay active.') :
      tr('正在使用默认中继。','Managed relay active.');
  }
}

function updateLocale(value) {
  if (typeof value !== 'string') return;
  const language = value.trim().toLowerCase().split(/[-_]/)[0];
  const next = language === 'zh' ? 'zh-CN' : language === 'en' ? 'en' : '';
  if (!next || locale === next) return;
  locale = next;
  renderLanguage();
  render();
}

async function syncVosLocale() {
  if (window.parent === window) return;
  for (let attempt = 0; attempt < 60 && !window.vos_platform; attempt++) {
    await new Promise(resolve => setTimeout(resolve,100));
  }
  const bridge = window.vos_platform;
  let revision = 0;
  bridge?.broadcast?.on?.('locale-change', (event) => {
    revision++;
    updateLocale(event?.locale);
  });
  const requestedAt = revision;
  try {
    const snapshot = await bridge?.getState?.();
    if (revision === requestedAt) updateLocale(snapshot?.locale);
  } catch {
    // The locale broadcast can still update the page when the initial read fails.
  }
}

class UiError extends Error {
  constructor(zh, en) {
    super(en);
    this.labels = [zh, en];
  }
}

function setNotice(error, fromAction = false) {
  actionNotice = Boolean(error) && fromAction;
  notice = error && (error.labels || ['连接失败，请稍后重试。', 'Connection failed. Try again shortly.']);
  renderLanguage();
}

const base64url = bytes => btoa(String.fromCharCode(...bytes)).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');
async function authorize() {
  if (token && Date.now() < tokenExpiry) return token;
  if (!authorizing) authorizing = authorizeWithVos().finally(() => { authorizing = undefined; });
  return authorizing;
}
async function authorizeWithVos() {
  let oauth;
  for (let tryIndex = 0; tryIndex < 30 && !oauth; tryIndex++) {
    oauth = window.vos_platform?.api?.v1000?.oauth2;
    if (!oauth?.authorize || !oauth?.token) {
      oauth = undefined;
      await new Promise(resolve => setTimeout(resolve,100));
    }
  }
  if (!oauth) throw new UiError('请从 VOS 应用入口打开。','Open this page from the VOS app drawer.');
  const state = base64url(crypto.getRandomValues(new Uint8Array(24)));
  const verifier = base64url(crypto.getRandomValues(new Uint8Array(32)));
  const challenge = base64url(new Uint8Array(await crypto.subtle.digest('SHA-256',new TextEncoder().encode(verifier))));
  const response = await oauth.authorize({client_id:appID,response_type:'code',scope:'openid profile',state,
    code_challenge:challenge,code_challenge_method:'S256'});
  if (!response?.code || response.state !== state) throw new UiError('VOS 登录状态无效。','VOS authentication state is invalid.');
  const result = await oauth.token({grant_type:'authorization_code',code:response.code,code_verifier:verifier,client_id:appID});
  if (!result?.access_token) throw new UiError('无法取得应用登录凭据。','Could not obtain the app login token.');
  token = result.access_token;
  tokenExpiry = Date.now() + Math.max(1, Number(result.expires_in) - 30) * 1000;
  return token;
}

async function api(path, method='GET', body) {
  const authorization = await authorize();
  const response = await fetch('./api/knock/'+path,{method,cache:'no-store',redirect:'error',
    headers:{Authorization:'Bearer '+authorization, ...(body ? {'Content-Type':'application/json'} : {})},
    body:body && JSON.stringify(body),signal:AbortSignal.timeout(9000)});
  if (!response.ok) {
    const result = await response.json().catch(() => ({}));
    if (result.error === 'support_device_identity_unavailable') {
      throw new UiError('设备登记暂时无法验证，请联系部署管理员。','The device registration could not be verified. Contact your deployment administrator.');
    }
    if (result.error === 'support_host_not_ready') {
      throw new UiError('宿主机协助环境检查失败。请联系部署管理员检查宿主机代理、vos_support 权限和本机服务。','Host preflight failed. Ask your deployment administrator to check the host agent, vos_support permissions, and local services.');
    }
    const errors = {
      403:['需要 VOS 管理员权限。','A VOS administrator is required.'],
      409:['该操作与当前状态冲突，或请求已超时。','This action conflicts with the session state or has expired.'],
      503:['设备尚未登记，或协助服务不可达。','This device is not enrolled or support is unavailable.'],
    };
    throw new UiError(...(errors[response.status] || [`请求失败 (${response.status})`, `Request failed (${response.status})`]));
  }
  return response.status === 204 ? undefined : response.json();
}

function formatDuration(minutes) {
  if (minutes >= 60 && minutes % 60 === 0) return minutes / 60 + ' ' + tr('小时','h');
  return minutes + ' ' + tr('分钟','min');
}
function make(tag,text) {
  const item = document.createElement(tag);
  item.textContent = text;
  return item;
}
function active(session) { return ['pending','requested','approved','ready','reconnecting'].includes(session.state); }
function render() {
  const terminal = new Map(history.map(entry => [entry.id, entry]));
  const lists = {incoming: [], active: [], history: []};
  for (const session of sessions) {
    const bucket = session.state === 'requested' && session.initiator === 'developer'
      ? 'incoming' : active(session) ? 'active' : 'history';
    if (bucket === 'history') terminal.set(session.id, session);
    else if (!offline) lists[bucket].push(session);
  }
  lists.history = Array.from(terminal.values()).sort((a,b) => Date.parse(b.created_at) - Date.parse(a.created_at));
  const latestRequest = [...sessions, ...lists.history]
    .filter(item => item.initiator === 'customer')
    .sort((a,b) => Date.parse(b.created_at) - Date.parse(a.created_at))[0];
  byID('declined-notice').hidden = latestRequest?.state !== 'denied';
  byID('incoming-count').textContent = lists.incoming.length;
  byID('active-count').textContent = lists.active.length;
  byID('start-button').disabled = !loaded || offline || acting.has('start');
  const empty = {
    incoming: tr('暂无待批准请求。','No offers awaiting approval.'),
    active: tr('目前没有未结束的协助。','No open sessions.'),
    history: historyLoaded || loaded ? tr('暂无协助记录。','No support history yet.') : tr('暂时无法读取协助记录。','Support history is unavailable.'),
  };
  const focus = document.activeElement?.dataset?.sessionAction;
  for (const [name, group] of Object.entries(lists)) {
    const container = byID(name);
    container.replaceChildren();
    if (!group.length) {
      const text = offline && name !== 'history' ? tr('暂时无法读取当前协助。','Current sessions are unavailable.') : empty[name];
      const placeholder = make('p',text);
      placeholder.className = 'empty';
      container.append(placeholder);
    }
    for (const session of group) {
      const item = make('article','');
      item.className = 'session-card';
      item.dataset.state = session.state;
      const header = make('div','');
      header.className = 'session-header';
      const status = make('span',states[session.state] ? tr(...states[session.state]) : session.state);
      status.className = 'status';
      const code = make('strong',session.pairing_code);
      code.className = 'session-code';
      code.title = tr('配对码','Pairing code');
      code.setAttribute('aria-label',code.title+' '+session.pairing_code);
      header.append(status,code);
      item.append(header);
      if (session.initiator === 'customer' && session.state === 'pending') {
        const pairingHint = make('p',tr('请把本机 UUID 和六位配对码告知开发者。','Share this six-digit code and the local device UUID with your developer.'));
        pairingHint.className = 'session-meta';
        item.append(pairingHint);
      }
      const meta = make('p','');
      meta.className = 'session-meta';
      const initiator = session.initiator === 'developer' ? tr('开发者主动发起','Developer offer') : tr('客户主动发起','Customer request');
      meta.append(make('span',session.developer_id ? tr('开发者','Developer')+' · '+session.developer_id : initiator));
      meta.append(make('span',tr('工作时长','Work duration')+' · '+formatDuration(session.duration_minutes || 30)));
      item.append(meta);
      if (active(session)) {
        const deadline = make('p','');
        deadline.className = 'session-meta';
        deadline.append(make('span',session.access_started_at ? tr('接入截止','Access ends') : tr('当前阶段截止','Current stage ends')));
        const time = make('time',new Date(session.expires_at).toLocaleString(locale));
        time.dateTime = session.expires_at;
        deadline.append(time);
        item.append(deadline);
      }
      const id = make('small',tr('会话 ID','Session ID')+' · '+session.id);
      id.className = 'session-id';
      item.append(id);
      if (active(session)) {
        const actions = make('div','');
        actions.className = 'actions';
        const add = (text, op, style) => {
          const button = make('button',text);
          button.type = 'button';
          button.disabled = acting.has(session.id);
          button.className = style || '';
          button.dataset.sessionAction = session.id+'/'+op;
          button.addEventListener('click',() => act(session.id,()=>api('sessions/'+session.id+'/'+op,'POST')));
          actions.append(button);
        };
        if (name === 'incoming') {
          item.append(make('p',accessMode === 'host_account'
            ? tr('批准后允许通过内置账号 ' + accessAccount() + ' 使用管理员权限。',
                  'Approval grants administrator access through the built-in ' + accessAccount() + ' account.')
            : tr('批准后允许通过 vos_support 使用管理员权限。','Approval grants administrator access through vos_support.')));
          add(tr('批准','Approve'),'approve-ssh');
          add(tr('拒绝','Decline'),'deny','danger');
        } else add(tr('结束协助','End support'),'end','secondary');
        item.append(actions);
      }
      container.append(item);
    }
  }
  if (focus) document.querySelectorAll('[data-session-action]').forEach(button => {
    if (button.dataset.sessionAction === focus && !button.disabled) button.focus({preventScroll:true});
  });
}
async function loadDeviceIdentity() {
  try {
    const {uuid, host_setup_required, access_mode, host_account} = await api('device');
    hostSetupRequired = host_setup_required === true;
    accessMode = access_mode || '';
    hostAccount = host_account || '';
    byID('device-uuid').textContent = uuid || '';
    byID('device-identity').hidden = !uuid;
    renderAccessNotice();
  } catch {
    // The normal session refresh reports connection or sign-in problems.
  }
}

const acknowledgingOffers = new Set();
function acknowledgeOffers() {
  for (const item of sessions) {
    if (item.initiator !== 'developer' || item.state !== 'requested' ||
        item.received_at || acknowledgingOffers.has(item.id)) continue;
    acknowledgingOffers.add(item.id);
    void api('sessions/' + item.id + '/received','POST')
      .catch(() => {})
      .finally(() => acknowledgingOffers.delete(item.id));
  }
}
async function refresh() {
  if (refreshing) return;
  refreshing = true;
  try {
    const [relay, stored, current] = await Promise.allSettled([api('relay'), api('history'), api('sessions'), loadDeviceIdentity()]);
    if (relay.status === 'fulfilled') {
      relayMode = relay.value.mode;
      byID('content').hidden = false;
      byID('device-summary').hidden = false;
    }
    if (stored.status === 'fulfilled') {
      history = stored.value;
      historyLoaded = true;
    }
    offline = current.status === 'rejected';
    if (!offline) {
      sessions = current.value;
      loaded = true;
    }
    const signature = JSON.stringify([sessions, history, loaded, historyLoaded, offline]);
    if (signature !== renderedSessions) {
      renderedSessions = signature;
      render();
    }
    if (!offline) acknowledgeOffers();
    if (!actionNotice) {
      const setup = hostSetupRequired && accessMode !== 'host_account' ? new UiError(
        '宿主机协助服务尚未就绪。请在 VOS 宿主机运行 V-Knock 安装脚本。',
        'The host support service is not ready. Run the V-Knock installer on the VOS host.'
      ) : undefined;
      setNotice(setup || (offline ? current.reason : relay.status === 'rejected' ? relay.reason : undefined));
    }
  } catch(err) { setNotice(err); }
  finally { refreshing=false; }
}
async function act(key, fn) {
  if (acting.has(key)) return;
  acting.add(key);
  setNotice(undefined);
  render();
  try {
    await fn();
    await refresh();
  } catch(err) { setNotice(err, true); }
  finally { acting.delete(key);render(); }
}
const presets = document.querySelectorAll('[data-duration]');
const duration = byID('duration');
const durationUnit = byID('duration-unit');
const minutes = () => Number(duration.value) * (durationUnit.value === 'hour' ? 60 : 1);
function reflectDuration() {
  presets.forEach(button => button.setAttribute('aria-pressed',String(Number(button.dataset.duration) === minutes())));
}
presets.forEach(button => button.addEventListener('click',() => {
  durationUnit.value = 'min';
  duration.value = button.dataset.duration;
  reflectDuration();
}));
duration.addEventListener('input',reflectDuration);
durationUnit.addEventListener('change',reflectDuration);
byID('start').addEventListener('submit',event=>{
  event.preventDefault();
  const requestedMinutes = minutes();
  if (!Number.isSafeInteger(requestedMinutes) || requestedMinutes < 1) {
    setNotice(new UiError('请选择可以换算为正整数分钟的时长。','Enter a duration that converts to positive whole minutes.'));
    return;
  }
  void act('start',()=>api('sessions/start-ssh','POST',{duration_minutes:requestedMinutes}));
});
byID('relay').addEventListener('submit',event=>{
  event.preventDefault();
  const body={host:byID('host').value.trim(),port:Number(byID('port').value),token:byID('relay-token').value};
  void act('relay',async () => {
    await api('relay','POST',body);
    byID('relay').reset();
  });
});
byID('relay-reset').addEventListener('click',()=>void act('relay',()=>api('relay','DELETE')));
renderLanguage();
void syncVosLocale();
void refresh();
setInterval(refresh,4000);
