// Run the embedded panel with an in-memory DOM and mocked APIs. No daemon writes.
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const html = fs.readFileSync(path.join(__dirname, '../internal/httpapi/index.html'), 'utf8');
const script = html.split('<script>')[1].split('</script>')[0];
const dataName = key => key.replace(/-([a-z])/g, (_, c) => c.toUpperCase());
class Element {
  constructor(tag = 'div') {
    this.tagName = tag; this.children = []; this.dataset = {}; this.style = {};
    this.attributes = {}; this.listeners = {}; this.hidden = false; this.disabled = false; this.value = '';
  }
  set textContent(value) { this.content = String(value); this.children = []; }
  get textContent() { return (this.content || '') + this.children.map(x => x.textContent).join(''); }
  append(...children) { for (const child of children) { child.parentElement = this; this.children.push(child); } }
  replaceChildren(...children) { this.content = ''; this.children = []; this.append(...children); }
  setAttribute(key, value) { this.attributes[key] = String(value); }
  getAttribute(key) { return this.attributes[key]; }
  removeAttribute(key) { delete this.attributes[key]; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  matches(selector) {
    const tag = selector.match(/^[a-z][a-z0-9]*/);
    if (tag && this.tagName !== tag[0]) return false;
    for (const [, name, value] of selector.matchAll(/\[([^=\]]+)(?:=["']?([^"'\]]+)["']?)?\]/g)) {
      const found = name.startsWith('data-') ? this.dataset[dataName(name.slice(5))] : this[name] ?? this.attributes[name];
      if (found === undefined || value !== undefined && found !== value) return false;
    }
    return true;
  }
  querySelectorAll(selector) { return this.children.flatMap(child => [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)]); }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  closest(selector) { return this.matches(selector) ? this : this.parentElement?.closest(selector); }
  showModal() { this.open = true; }
  close() { this.open = false; }
  setCustomValidity(value) { this.validityMessage = value; }
  reportValidity() { return !this.validityMessage && !Object.values(this.elements || {}).some(x => x.validityMessage); }
  reset() { for (const el of Object.values(this.elements)) { el.value = ''; el.checked = false; } }
  focus() {}
  select() {}
  async fire(type, target = this) {
    for (const handler of this.listeners[type] || []) await handler({target, preventDefault(){}});
  }
}
const elements = new Map();
for (const [, tag, attributes, id] of html.matchAll(/<([a-z][a-z0-9]*)\b([^>]*\bid="([^"]+)"[^>]*)>/g)) {
  assert.ok(!elements.has(id), `duplicate ID: ${id}`);
  const el = new Element(tag); el.hidden = /\bhidden\b/.test(attributes); elements.set(id, el);
}
const byId = id => { assert.ok(elements.has(id), `missing panel element: ${id}`); return elements.get(id); };
const tabs = new Element('nav');
for (const view of ['sessions', 'sources', 'devices', 'settings']) {
  const button = new Element('button'); button.dataset.view = view; tabs.append(button);
}
function form(id, fields) {
  const el = byId(id); el.elements = {};
  for (const name of fields) { const input = new Element('input'); input.name = name; el.elements[name] = input; el.append(input); }
  const button = new Element('button'); button.type = 'submit'; el.append(button); return el;
}
const timeoutForm = byId('session-settings-form'); timeoutForm.elements = {minutes:byId('session-timeout')};
const save = new Element('button'); save.type = 'submit'; timeoutForm.append(byId('session-timeout'), save);
form('server-form', ['id', 'name', 'url', 'token', 'fingerprint', 'enabled']);
for (const setting of ['tft_brightness', 'led_brightness', 'rotation']) {
  const el = new Element('form'); el.dataset.setting = setting; el.elements = {value:new Element('input')};
  const button = new Element('button'); button.type = 'submit'; el.append(el.elements.value, button); byId('device-dialog').append(el);
}
const stamp = '2026-10-11T04:00:00Z';
let sessions = [
  {provider:'codex',session_id:'same-id',host_label:'LOCAL',session_short_name:'S1',state:'working',project:'local',last_event_at:stamp,context_usage:{used_percent:0,used_tokens:0,window_tokens:100}},
  {provider:'claude',session_id:'permission',host_label:'LOCAL',state:'permission_required',project:'<img src=x onerror=alert(1)>',last_event_at:stamp,last_message:'<script>unsafe</script>',last_task:{status:'failed',message:'test error',finished_at:stamp}},
  {provider:'codex',session_id:'same-id',host_label:'HSVR',state:'task_success',cwd:'C:\\work\\remote',last_event_at:stamp},
  {provider:'custom',session_id:'idle',state:'ready',project:'idle',last_event_at:stamp}
];
const device = {device_id:'a'.repeat(32),key:'device-key',action_path:'/v1/devices/'+'a'.repeat(32),state:'online',can_eject:true,firmware:'test',settings:{tft_brightness:60,led_brightness:40,rotation:90}};
let runtime = {settings:{session_timeout_minutes:5},config:{sources:[{id:'remote',name:'HSVR',url:'https://example.test:8766',enabled:true,fingerprint:'a'.repeat(64)}]},sources:[{id:'remote',name:'HSVR',url:'https://example.test:8766',enabled:true,state:'online'}],local:{providers:[{name:'Codex',detected:true,hooks_installed:true}]},clients:[],remote_enabled:true};
const requests = [], intervals = [];
let offline = false;
let confirmation = false;
let rejectHistory = false;
let historyGate = null;
const context = vm.createContext({document:{title:'',getElementById:byId,createElement:tag=>new Element(tag),createTextNode:value=>{const el = new Element('#text'); el.textContent=value; return el;},querySelector:selector=>selector === '.tabs' ? tabs : null,querySelectorAll:selector=>selector === '.tabs button' ? tabs.children : []},navigator:{clipboard:{writeText:async()=>{}}},confirm:()=>confirmation,setInterval:fn=>intervals.push(fn),fetch:async(url, options={})=>{
  requests.push({url,options});
  if (offline) throw new Error('offline');
  let body = {};
  if (url === '/v1/sessions' && options.method === 'DELETE') {
    if (historyGate) await historyGate;
    if (rejectHistory) return {ok:false,status:409,text:async()=> 'session is not ended'};
    const ref = JSON.parse(options.body);
    sessions = sessions.filter(item => item.state !== 'ended' || item.provider !== ref.provider || item.session_id !== ref.session_id || (item.source_id || '') !== ref.source_id || (item.source_epoch || '') !== ref.source_epoch);
    return {ok:true,status:204};
  }
  if (url === '/v1/sessions/clear-ended') {
    const scope = JSON.parse(options.body), before = sessions.length;
    sessions = sessions.filter(item => item.state !== 'ended' || scope.source_id && (item.source_id !== scope.source_id || (item.source_epoch || '') !== scope.source_epoch));
    body = {deleted:before-sessions.length};
  }
  if (url === '/v1/auth') body={password_set:true,authenticated:true,can_setup:true};
  if (url === '/v1/web-access') body={external_access:false,listen:'127.0.0.1:8765',active_listen:'127.0.0.1:8765',restart_required:false,can_configure:true,can_restart:true};
  if (url === '/v1/status') body={total:sessions.length,sessions};
  if (url === '/v1/runtime') body=runtime;
  if (url === '/v1/devices') body=[device];
  if (url === '/v1/codex-usage') body={available:true,limits:[{name:'Codex',primary:{usedPercent:0,windowDurationMins:300},secondary:{usedPercent:120,windowDurationMins:10080}}]};
  if (url === '/v1/update') body={current_version:'test',platform:'test',can_upgrade:false};
  if (url === '/v1/settings') body={session_timeout_minutes:12};
  return {ok:true,status:200,json:async()=>body,text:async()=>'',headers:{get:()=> 'application/json'}};
}});
vm.runInContext(script, context);
const tick = () => new Promise(resolve=>setImmediate(resolve));
const stateButton = key => byId('state-filters').children.find(x=>x.dataset.filter===key);
const hostButton = key => byId('host-filters').children.find(x=>x.dataset.host===key);
const switchView = async view => { await tabs.fire('click',tabs.children.find(x=>x.dataset.view===view)); };
(async()=>{
  await tick();
  assert.equal(byId('connection-text').textContent, '实时连接');
  assert.equal(byId('sessions').children.length,4);
  assert.equal(byId('sessions').children[0].dataset.state,'permission_required','attention sorts first');
  assert.equal(byId('sessions-view').hidden,false);
  for (const view of ['sources','devices','settings']) assert.equal(byId(`${view}-view`).hidden,true);
  assert.equal(byId('sessions').querySelectorAll('img').length,3,'untrusted project text must not become HTML');
  assert.match(byId('sessions').textContent,/<script>unsafe<\/script>/);
  assert.equal(byId('usage').querySelectorAll('span[role=progressbar]')[1].getAttribute('aria-valuenow'),'100','usage bars clamp to 100');
  const localCard = byId('sessions').children.find(x=>x.textContent.includes('local'));
  assert.match(localCard.textContent,/0%/,'zero context usage is valid');
  await byId('host-filters').fire('click',hostButton('LOCAL'));
  assert.equal(byId('sessions').children.length,3,'missing host labels fall back to LOCAL');
  assert.equal(stateButton('all').textContent,'全部3');
  await byId('state-filters').fire('click',stateButton('attention'));
  assert.equal(byId('sessions').children.length,1);
  await byId('sessions').children[0].querySelector('button').fire('click');
  assert.equal(byId('detail-dialog').open,true);
  assert.match(byId('detail-body').textContent,/test error/,'task result remains available in details');
  assert.match(byId('detail-body').textContent,/确认此请求/);
  assert.equal(byId('detail-body').querySelectorAll('script').length,0);
  await byId('detail-close').fire('click');
  await byId('host-filters').fire('click',hostButton('HSVR'));
  assert.equal(byId('sessions').children.length,0);
  assert.equal(byId('empty').hidden,false);
  assert.equal(byId('clear-filters').hidden,false);
  await byId('clear-filters').fire('click');
  assert.equal(byId('sessions').children.length,4);
  await switchView('sources');
  assert.equal(byId('sources-view').hidden,false);
  assert.equal(byId('sessions-view').hidden,true);
  assert.equal(byId('page-title').textContent,'来源管理');
  assert.equal(byId('page-stat').children[0].textContent,'2');
  assert.match(byId('local-source').textContent,/hooks 已配置/);
  await switchView('settings');
  const timeout = byId('session-timeout'); timeout.value='12'; await timeout.fire('input');
  await intervals[1]();
  assert.equal(timeout.value,'12','polling must preserve unsaved settings');
  await timeoutForm.fire('submit');
  const settingsRequest = requests.find(x=>x.url==='/v1/settings');
  assert.deepEqual(JSON.parse(settingsRequest.options.body),{session_timeout:'12m'});
  assert.match(byId('session-settings-result').textContent,/已保存/);
  await switchView('devices');
  assert.equal(byId('page-stat').children[0].textContent,'1');
  const configure = byId('devices').querySelectorAll('button').find(x=>!x.dataset.deviceAction);
  await byId('devices').fire('click', configure);
  assert.equal(byId('device-dialog').open,true);
  const brightness = byId('device-dialog').querySelectorAll('form')[0];
  assert.equal(brightness.elements.value.value,'60');
  brightness.elements.value.value='80'; await byId('device-dialog').fire('submit',brightness);
  const deviceRequest = requests.find(x=>x.url.endsWith('/settings') && x.url.includes('/devices/'));
  assert.deepEqual(JSON.parse(deviceRequest.options.body),{tft_brightness:80});
  assert.equal(deviceRequest.options.method,'PATCH');
  await switchView('sessions');
  assert.equal(byId('clear-ended').hidden,true,'finished tasks are not ended sessions');
  sessions.push(
    {provider:'codex',session_id:'ended',source_id:'local-node',host_label:'LOCAL',state:'ended',last_event_at:stamp},
    {provider:'codex',session_id:'ended',source_id:'remote-node',source_epoch:'epoch',host_label:'HSVR',state:'ended',last_event_at:stamp}
  );
  await intervals[1]();
  assert.equal(byId('sessions').querySelectorAll('button').filter(x=>x.textContent==='删除记录').length,2,'only ended cards have delete controls');
  assert.equal(stateButton('ended').textContent,'已结束2');
  await byId('state-filters').fire('click',stateButton('ended'));
  assert.equal(byId('sessions').children.length,2,'history filter excludes completed but live tasks');
  await byId('state-filters').fire('click',stateButton('all'));
  let remove = byId('sessions').querySelectorAll('button').find(x=>x.textContent==='删除记录');
  await remove.fire('click');
  assert.equal(requests.filter(x=>x.options.method==='DELETE').length,0,'cancel must not send a deletion');
  confirmation=true; rejectHistory=true;
  await remove.fire('click');
  assert.match(byId('session-history-result').textContent,/状态已变化/);
  assert.equal(byId('sessions').children.length,6,'failed deletion keeps the snapshot');
  rejectHistory=false;
  await byId('host-filters').fire('click',hostButton('HSVR'));
  await byId('clear-ended').fire('click');
  const cleanup = requests.find(x=>x.url==='/v1/sessions/clear-ended');
  assert.deepEqual(JSON.parse(cleanup.options.body),{source_id:'remote-node',source_epoch:'epoch'},'bulk cleanup respects selected source');
  assert.equal(sessions.length,5,'remote cleanup preserves the local record and live remote task');
  await byId('clear-filters').fire('click');
  remove = byId('sessions').querySelectorAll('button').find(x=>x.textContent==='删除记录');
  let releaseHistory;
  historyGate = new Promise(resolve=>{releaseHistory=resolve;});
  const deletion = remove.fire('click');
  assert.equal(byId('clear-ended').disabled,true,'disable other deletion actions while pending');
  const requestCount = requests.filter(x=>x.options.method==='DELETE').length;
  await remove.fire('click');
  assert.equal(requests.filter(x=>x.options.method==='DELETE').length,requestCount,'ignore repeated clicks');
  releaseHistory(); await deletion; historyGate=null;
  const single = requests.filter(x=>x.options.method==='DELETE').at(-1);
  assert.deepEqual(JSON.parse(single.options.body),{source_id:'local-node',source_epoch:'',provider:'codex',session_id:'ended'});
  assert.equal(sessions.length,4,'single deletion preserves all live sessions');
  assert.equal(byId('sessions').children.length,4,'successful deletion refreshes immediately');
  assert.match(byId('session-history-result').textContent,/已删除 1/);
  assert.equal(byId('clear-ended').hidden,true);
  confirmation=false;
  offline=true; await intervals[1]();
  assert.equal(byId('connection-text').textContent,'连接中断');
  assert.equal(byId('sessions').children.length,4,'keep last snapshot while offline');
  assert.equal(byId('notice').hidden,false);
  offline=false; sessions=[]; await intervals[1]();
  assert.equal(byId('sessions').children.length,0);
  assert.equal(byId('empty').hidden,false);
  assert.equal(byId('notice').hidden,true);
  assert.equal(byId('empty-title').textContent,'还没有识别到会话');
  runtime={local:{providers:[]},sources:[],clients:[]}; await intervals[1]();
  assert.equal(byId('server-add').hidden,true,'hide unavailable source writes');
  assert.equal(byId('session-settings').hidden,true);
  console.log('Monitor panel behavior passed');
})().catch(error=>{console.error(error);process.exitCode=1;});
