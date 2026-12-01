'use strict';

const appID = 'com.ictrek.v-knock';
const byID = (id) => document.getElementById(id);
let locale = navigator.language.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en';
const tr = (cn, en) => locale === 'zh-CN' ? cn : en;

const strings = {
  title: ['远程协助', 'Remote support'], intro: ['发起限时协助，或处理开发者提出的接入请求。', 'Request timed support or review a developer’s offer.'],
  'incoming-title': ['待批准','Awaiting approval'], 'start-title': ['请求开发者协助','Request support'], 'duration-label': ['时长（分钟）','Duration (minutes)'],
  'start-button': ['发起协助','Request support'], 'history-title': ['本机协助记录','Support history on this device'],
  'advanced-title': ['高级设置','Advanced settings'], 'server-label': ['新中继地址','New relay address'],
  'port-label': ['端口','Port'], 'relay-token-label': ['新中继令牌','New relay token'],
  'relay-save': ['保存新配置','Save replacement'], 'relay-reset': ['恢复默认','Restore default'],
  'api-title': ['API 与使用说明','API and help'], 'api-summary': ['展开说明','Show details'],
  'api-reference': ['客户选填工作时长后发起。开发者提交公钥时开始计时。收到开发者主动请求时，核对配对码和工作时长后批准。设备写入公钥时开始计时。\n在 VOS 应用路径下，管理员可用应用 OAuth Bearer 调用 GET api/knock/sessions、POST api/knock/sessions/start-ssh（duration_minutes 1–120）、POST api/knock/sessions/{id}/{approve-ssh|deny|end}。高级中继通过 GET/POST/DELETE api/knock/relay 管理。', 'Select a work duration and request support. Access time begins when a developer submits their public key. For incoming offers, verify the pairing code and requested duration before approval. Access time begins when the device installs the key.\nUnder the VOS app URL, use an admin application OAuth bearer on GET api/knock/sessions, POST api/knock/sessions/start-ssh (duration_minutes 1–120), and POST api/knock/sessions/{id}/{approve-ssh|deny|end}. Manage advanced relay settings via GET/POST/DELETE api/knock/relay.'],
};
const states = {
  pending: ['等待开发者接单','Waiting for a developer'], requested: ['等待您批准','Waiting for your approval'],
  approved: ['设备正在准备','Preparing connection'], ready: ['协助进行中','Support in progress'],
  denied: ['已拒绝','Declined'], ended: ['已结束','Ended'], expired: ['已超时','Expired'],
};
let sessions = [];
let token = '';
let tokenExpiry = 0;
let refreshing = false;
let acting = false;
let relayMode;
let notice;

function renderLanguage() {
  document.documentElement.lang = locale;
  for (const [id, values] of Object.entries(strings)) byID(id).textContent = tr(...values);
  byID('message').textContent = notice ? tr(...notice) : '';
  if (relayMode !== undefined) {
    byID('relay-mode').textContent = relayMode === 'custom' ? tr('正在使用自定义中继。','Custom relay active.') :
      tr('正在使用默认中继。','Managed relay active.');
  }
}

function updateLocale(value) {
  if (typeof value !== 'string') return;
  const language = value.trim().toLowerCase().split(/[-_]/)[0];
  const next = {zh:'zh-CN', en:'en'}[language];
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
  bridge?.broadcast?.on?.('locale-change', ({locale: next}) => {
    revision++;
    updateLocale(next);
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

function setNotice(error) {
  notice = error && (error.labels || ['连接失败，请稍后重试。', 'Connection failed. Try again shortly.']);
  renderLanguage();
}

const base64url = bytes => btoa(String.fromCharCode(...bytes)).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');
async function authorize() {
  if (token && Date.now() < tokenExpiry) return token;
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
    const errors = {
      403:['需要 VOS 管理员权限。','A VOS administrator is required.'],
      409:['该操作与当前状态冲突，或请求已超时。','This action conflicts with the session state or has expired.'],
      503:['设备尚未登记，或协助服务不可达。','This device is not enrolled or support is unavailable.'],
    };
    throw new UiError(...(errors[response.status] || [`请求失败 (${response.status})`, `Request failed (${response.status})`]));
  }
  return response.status === 204 ? undefined : response.json();
}

function make(tag,text) {
  const item = document.createElement(tag);
  item.textContent = text;
  return item;
}
function active(session) { return ['pending','requested','approved','ready'].includes(session.state); }
function render() {
  const container = byID('history');
  const incoming = byID('incoming');
  container.replaceChildren();
  incoming.replaceChildren();
  const needsApproval = session => session.state === 'requested' && session.initiator === 'developer';
  byID('start-button').disabled = acting;
  if (!sessions.some(needsApproval)) incoming.append(make('p',tr('暂无待批准请求。','No offers awaiting approval.')));
  if (!sessions.some(session => !needsApproval(session))) container.append(make('p',tr('暂无协助记录。','No support history yet.')));
  for (const session of sessions) {
    const item = make('article','');
    const about = session.initiator === 'developer' ? tr('开发者主动发起','Developer offer') : tr('客户主动发起','Customer request');
    item.append(make('strong',(states[session.state] ? tr(...states[session.state]) : session.state)+' · '+session.pairing_code));
    item.append(make('p',about+' · '+tr('工作时长','Work duration')+' '+(session.duration_minutes || 30)+' '+tr('分钟','min')));
    if (session.developer_id) item.append(make('p',tr('开发者','Developer')+' · '+session.developer_id));
    item.append(make('small',tr('会话 ID','Session ID')+' · '+session.id));
    if (active(session)) {
      item.append(make('p',(session.access_started_at ? tr('接入截止','Access ends') : tr('当前阶段截止','Current stage ends'))+
        ' · '+new Date(session.expires_at).toLocaleString(locale)));
      const actions = make('div','');
      actions.className = 'actions';
      const add = (text, op, secondary=false) => {
        const btn = make('button',text);
        btn.type = 'button';
        btn.disabled = acting;
        if (secondary) btn.className='secondary';
        btn.addEventListener('click',() => act(()=>api('sessions/'+session.id+'/'+op,'POST')));
        actions.append(btn);
      };
      if (needsApproval(session)) {
        add(tr('批准','Approve'),'approve-ssh');
        add(tr('拒绝','Decline'),'deny',true);
      } else add(tr('结束协助','End support'),'end',true);
      item.append(actions);
    }
    (needsApproval(session) ? incoming : container).append(item);
  }
}
async function refresh() {
  if (refreshing || acting) return;
  refreshing = true;
  try {
    const relay = await api('relay');
    byID('content').hidden=false;
    relayMode = relay.mode;
    renderLanguage();
    sessions = await api('sessions');
    setNotice();
    render();
  } catch(err) { setNotice(err); }
  finally { refreshing=false; }
}
async function act(fn) {
  if (acting) return;
  acting=true;
  render();
  try {
    await fn();
    acting=false;
    await refresh();
  } catch(err) { setNotice(err); }
  finally { acting=false;render(); }
}
byID('start').addEventListener('submit',event=>{
  event.preventDefault();
  void act(()=>api('sessions/start-ssh','POST',{duration_minutes:Number(byID('duration').value)}));
});
byID('relay').addEventListener('submit',event=>{
  event.preventDefault();
  const body={host:byID('host').value.trim(),port:Number(byID('port').value),token:byID('relay-token').value};
  byID('relay').reset();
  void act(()=>api('relay','POST',body));
});
byID('relay-reset').addEventListener('click',()=>void act(()=>api('relay','DELETE')));
renderLanguage();
void syncVosLocale();
void refresh();
setInterval(refresh,4000);
