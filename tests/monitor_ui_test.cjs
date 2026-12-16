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
  close() { this.open = false; for (const handler of this.listeners.close || []) handler({target:this}); }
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
for (const setting of ['tft_brightness', 'led_brightness', 'rotation', 'clock_theme', 'clock_rgb']) {
  const el = new Element('form'); el.dataset.setting = setting; el.elements = {value:new Element('input')};
  const button = new Element('button'); button.type = 'submit'; el.append(el.elements.value, button); byId('device-dialog').append(el);
}
// These controls belong to a persistent dialog, outside the polled device cards.
byId('firmware-file').files = [];
byId('firmware-form').append(byId('firmware-file'), byId('firmware-upload'));
byId('firmware-dialog').append(byId('firmware-form'));
const stamp = '2026-10-11T04:00:00Z';
let peripheralState = {devices:[
  {id:'keyboard',name:'<img src=x onerror=alert(1)>',kind:'keyboard',connected:true,battery_percent:0,observed_at:stamp},
  {id:'mouse',name:'Mouse',kind:'mouse',connected:true,battery_percent:null,note:'系统未提供电量'}
],updated_at:stamp,stale:false,poll_interval_seconds:60};
let peripheralFailure = false;
let serialState = {enabled:true,configurable:true,selected_ports:[],ports:[
  {name:'/dev/cu.agentmate',present:true,selected:false,state:'idle'},
  {name:'<img src=x onerror=alert(1)>',present:true,selected:false,state:'idle'}
]};
let rejectSerial = false, serialGate = null;
let bluetoothState = {supported:true,enabled:true,configurable:true,can_pair:true,adapter_state:'powered_on',scanning:false,devices:[
  {ble_identifier:'BLE-UUID-1',name:'AGM-C3-4FA2',rssi:-51,paired:false,state:'discovered'}
]};
let bleAttemptsLeft = 3;
let sessions = [
  {provider:'codex',session_id:'same-id',host_label:'LOCAL',session_short_name:'S1',state:'working',project:'local',last_event_at:stamp,context_usage:{used_percent:0,used_tokens:0,window_tokens:100}},
  {provider:'claude',session_id:'permission',host_label:'LOCAL',state:'permission_required',project:'<img src=x onerror=alert(1)>',last_event_at:stamp,last_message:'<script>unsafe</script>',last_task:{status:'failed',message:'test error',finished_at:stamp}},
  {provider:'codex',session_id:'same-id',host_label:'HSVR',state:'task_success',cwd:'C:\\work\\remote',last_event_at:stamp},
  {provider:'custom',session_id:'idle',state:'ready',project:'idle',last_event_at:stamp}
];
const device = {device_id:'a'.repeat(32),key:'device-key',action_path:'/v1/devices/'+'a'.repeat(32),state:'online',can_eject:true,model:'AGM-C3',firmware:'v2.1',ota:{max_image_size:1703936},firmware_update:{model:'AGM-C3',current_version:'v2.1',can_check:true,can_upgrade:false,available:false},settings:{tft_brightness:60,led_brightness:40,rotation:90}};
let runtime = {settings:{session_timeout_minutes:5},config:{sources:[{id:'remote',name:'HSVR',url:'https://example.test:8766',enabled:true,fingerprint:'a'.repeat(64)}]},sources:[{id:'remote',name:'HSVR',url:'https://example.test:8766',enabled:true,state:'online'}],local:{providers:[{name:'Codex',detected:true,hooks_installed:true}]},clients:[],remote_enabled:true};
const requests = [], intervals = [];
let offline = false;
let confirmation = false;
let rejectHistory = false;
let historyGate = null;
let rejectFirmware = false, uploadGate = null, checkGate = null, onlineFailure = false, releaseMissing = false;
const context = vm.createContext({TextDecoder,document:{title:'',getElementById:byId,createElement:tag=>new Element(tag),createTextNode:value=>{const el = new Element('#text'); el.textContent=value; return el;},querySelector:selector=>selector === '.tabs' ? tabs : null,querySelectorAll:selector=>selector === '.tabs button' ? tabs.children : []},navigator:{clipboard:{writeText:async()=>{}}},confirm:()=>confirmation,setInterval:fn=>intervals.push(fn),fetch:async(url, options={})=>{
  requests.push({url,options});
  if (offline) throw new Error('offline');
  if (url.endsWith('/update/check')) {
    device.firmware_update.checking=true;
    if (checkGate) await checkGate;
    device.firmware_update={model:'AGM-C3',current_version:device.firmware,can_check:true,checking:false,checked_at:stamp,no_release:releaseMissing,available:!releaseMissing,can_upgrade:!releaseMissing,latest:releaseMissing ? null : {version:'v2.2',size:1300,notes_url:'https://git.eehut.com/notes'}};
    return {ok:true,status:200,json:async()=>device.firmware_update};
  }
  if (url.endsWith('/update/upgrade')) {
    if (onlineFailure) return {ok:false,status:409,text:async()=> 'firmware release changed; check again'};
    device.state='upgrading';device.firmware_update.can_upgrade=false;
    device.upgrade={target_version:'v2.2',phase:'downloading',received:650,size:1300};
    return {ok:true,status:202,json:async()=>device.upgrade};
  }
  if (url.endsWith('/cancel-upgrade')) {device.state='online';device.upgrade={...device.upgrade,phase:'cancelled'};device.firmware_update.can_upgrade=true;}
  if (url.endsWith('/upgrade') && url.includes('/devices/')) {
    if (uploadGate) await uploadGate;
    if (rejectFirmware) return {ok:false,status:409,text:async()=> 'device not ready'};
    return {ok:true,status:202,json:async()=>({phase:'queued'})};
  }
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
  if (url === '/v1/serial-ports') {
    if (options.method === 'PATCH') {
      if (serialGate) await serialGate;
      if (rejectSerial) return {ok:false,status:500,text:async()=> 'could not save serial port selection'};
      const selected = JSON.parse(options.body).selected_ports;
      serialState = {...serialState,selected_ports:selected,ports:serialState.ports.map(port=>({...port,selected:selected.includes(port.name),state:selected.includes(port.name)?'waiting':'idle'}))};
    }
    body=serialState;
  }
  if (url === '/v1/bluetooth') {
    if (options.method === 'PATCH') {
      bluetoothState = {...bluetoothState, enabled:Boolean(JSON.parse(options.body).enabled), scanning:false};
    }
    body=bluetoothState;
  }
  if (url === '/v1/bluetooth/scan') {
    bluetoothState = {...bluetoothState, scanning:Boolean(JSON.parse(options.body).active)};
    body=bluetoothState;
  }
  if (url === '/v1/bluetooth/pair/start') {
    bleAttemptsLeft = 3;
    const req = JSON.parse(options.body);
    return {ok:true,status:200,json:async()=>({ble_identifier:req.ble_identifier,device_id:'4'.repeat(32),model:'AGM-C3',name:'AGM-C3-4FA2',remaining_seconds:120,attempts_remaining:3})};
  }
  if (url === '/v1/bluetooth/pair/confirm') {
    const req = JSON.parse(options.body);
    if (req.code !== '048219') {
      bleAttemptsLeft--;
      const errBody = JSON.stringify({error:'incorrect 6-digit verification code',attempts_remaining:bleAttemptsLeft});
      return {ok:false,status:422,text:async()=>errBody};
    }
    bluetoothState = {...bluetoothState, devices:[{ble_identifier:req.ble_identifier,device_id:'4'.repeat(32),model:'AGM-C3',name:'AGM-C3-4FA2',rssi:-51,paired:true,state:'standby_wired',suppressed_by_wired:true}]};
    return {ok:true,status:200,json:async()=>({device_id:'4'.repeat(32)})};
  }
  if (url === '/v1/peripherals/display') {
    peripheralState={...peripheralState,selected_ids:JSON.parse(options.body).selected_ids};
    return {ok:true,status:200,json:async()=>peripheralState};
  }
  if (url === '/v1/peripherals') {
    if (peripheralFailure) throw new Error('peripherals unavailable');
    body=peripheralState;
  }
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
  assert.equal(byId('serial-ports').querySelectorAll('input[data-serial-port]').length,2);
  assert.equal(byId('serial-ports').querySelectorAll('img').length,0,'serial port names are text');
  const serialWrites=()=>requests.filter(x=>x.url==='/v1/serial-ports' && x.options.method==='PATCH');
  assert.equal(serialWrites().length,0,'listing serial ports must not auto-select');
  let serialInputs=byId('serial-ports').querySelectorAll('input[data-serial-port]');
  assert.equal(serialInputs[0].checked,false,'no port is selected by default');
  serialInputs[0].checked=true;
  let releaseSerial;
  serialGate=new Promise(resolve=>{releaseSerial=resolve;});
  const selection=byId('serial-ports').fire('change',serialInputs[0]);
  assert.equal(serialInputs[0].disabled,true,'disable selection while a save is pending');
  await byId('serial-ports').fire('change',serialInputs[0]);
  assert.equal(serialWrites().length,1,'ignore duplicate changes during a pending save');
  await intervals[1]();
  assert.equal(byId('serial-ports').querySelectorAll('input[data-serial-port]')[0],serialInputs[0],'polling must preserve pending serial choices');
  releaseSerial();await selection;serialGate=null;
  assert.deepEqual(JSON.parse(serialWrites()[0].options.body),{selected_ports:['/dev/cu.agentmate']});
  serialInputs=byId('serial-ports').querySelectorAll('input[data-serial-port]');
  assert.equal(serialInputs[0].checked,true);
  assert.equal(serialInputs[0].disabled,false,'allow editing after saving');
  assert.match(byId('serial-ports-result').textContent,/仅扫描选中/);
  rejectSerial=true;serialInputs[0].checked=false;
  await byId('serial-ports').fire('change',serialInputs[0]);
  assert.match(byId('serial-ports-result').textContent,/could not save/);
  serialInputs=byId('serial-ports').querySelectorAll('input[data-serial-port]');
  assert.equal(serialInputs[0].checked,true,'failed save restores the active selection');
  rejectSerial=false;serialInputs[0].checked=false;
  await byId('serial-ports').fire('change',serialInputs[0]);
  assert.deepEqual(JSON.parse(serialWrites().at(-1).options.body),{selected_ports:[]});
  assert.match(byId('serial-ports-result').textContent,/所有串口均停止扫描并已释放/);
  assert.equal(byId('sessions').children.length,4);
  assert.equal(byId('peripherals').children.length,2);
  assert.match(byId('peripherals').textContent,/0%/,'zero battery must be displayed');
  assert.match(byId('peripherals').textContent,/电量未知/);
  assert.equal(byId('peripherals').querySelectorAll('img').length,0,'device names are text');
  assert.equal(byId('peripherals').querySelectorAll('div[data-low=true]').length,1,'low battery indication');
  peripheralState={...peripheralState,display_configurable:true,selected_ids:['keyboard']};
  await intervals[1]();
  let displayInputs=byId('peripherals').querySelectorAll('input[data-peripheral-id]');
  assert.equal(displayInputs.length,2);
  assert.equal(displayInputs[0].checked,true);
  displayInputs[1].checked=true;
  await byId('peripherals').listeners.change[0]({target:displayInputs[1]});
  assert.deepEqual(peripheralState.selected_ids,['keyboard','mouse']);
  assert.match(byId('peripherals').textContent,/显示到设备/);
  peripheralState={...peripheralState,display_configurable:false,selected_ids:[]};
  peripheralState={...peripheralState,stale:true,error:'permission denied'};
  await intervals[1]();
  assert.equal(byId('peripherals-notice').hidden,false);
  assert.match(byId('peripherals-notice').textContent,/上次结果/);
  assert.match(byId('peripherals').textContent,/上次已连接/);
  peripheralFailure=true;
  await intervals[1]();
  assert.equal(byId('connection-text').textContent,'实时连接','peripheral failure must not fail session refresh');
  assert.match(byId('peripherals-notice').textContent,/无法获取最新/);
  peripheralFailure=false;
  peripheralState={devices:[],updated_at:stamp,stale:false};
  await intervals[1]();
  assert.match(byId('peripherals').textContent,/未发现已连接/,'disconnected devices removed');
  assert.equal(byId('peripherals-notice').hidden,true,'successful refresh clears error');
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
  const colorForm = byId('device-dialog').querySelector('form[data-setting="clock_rgb"]');
  const themeForm = byId('device-dialog').querySelector('form[data-setting="clock_theme"]');
  assert.equal(colorForm.hidden,true,'old firmware hides custom RGB');
  assert.equal(themeForm.hidden,true,'unknown theme capability hides presets');
  assert.equal(byId('clock-theme-custom').disabled,true);
  device.clock_theme='MINT';
  await byId('devices').fire('click',configure);
  assert.equal(themeForm.hidden,false,'legacy themes remain available');
  assert.equal(themeForm.elements.value.value,'MINT');
  assert.equal(colorForm.hidden,true);
  device.clock_rgb={r:18,g:171,b:239}; device.clock_theme='CUSTOM';
  await byId('devices').fire('click',configure);
  assert.equal(colorForm.hidden,false);
  assert.equal(colorForm.elements.value.value,'#12abef');
  assert.equal(themeForm.elements.value.value,'CUSTOM');
  assert.equal(byId('clock-theme-custom').disabled,false);
  colorForm.elements.value.value='#00ff80';
  await intervals[1]();
  assert.equal(colorForm.elements.value.value,'#00ff80','polling preserves unsaved color');
  await byId('device-dialog').fire('submit',colorForm);
  assert.deepEqual(JSON.parse(requests.at(-1).options.body),{clock_rgb:{r:0,g:255,b:128}});
  themeForm.elements.value.value='CUSTOM';
  await byId('device-dialog').fire('submit',themeForm);
  assert.deepEqual(JSON.parse(requests.at(-1).options.body),{clock_theme:'CUSTOM'});
  device.clock_rgb={r:0,g:0,b:0};
  await byId('devices').fire('click',configure);
  assert.equal(colorForm.elements.value.value,'#000000','black is a valid saved color');
  delete device.clock_rgb;
  device.clock_theme='AMBER';
  await byId('devices').fire('click',configure);
  assert.equal(colorForm.hidden,true,'switching back to old firmware removes custom controls');
  assert.equal(byId('clock-theme-custom').disabled,true);
  await byId('device-dialog').close();
  const uploadRequests = () => requests.filter(x => x.url.endsWith('/upgrade') && x.url.includes('/devices/'));
  const openFirmware = async () => {
    const button = byId('devices').querySelectorAll('button').find(x=>x.dataset.firmwareSelect);
    assert.ok(button, 'online OTA device offers firmware upgrade');
    await byId('devices').fire('click',button);
  };
  await openFirmware();
  assert.equal(byId('firmware-dialog').open,true);
  assert.equal(byId('firmware-upload').disabled,true,'wait for a validated file');
  const firmwareInput = byId('firmware-file');
  const image = new Uint8Array(1300), view = new DataView(image.buffer);
  image[0]=0xe9; view.setUint16(12,5,true); view.setUint32(32,0xabcd5432,true);
  image.set(Buffer.from('2.2'),48); image.set(Buffer.from('agentmate_esp32'),80);
  let finishRead;
  firmwareInput.files=[{name:'firmware.bin',size:image.length,arrayBuffer:()=>new Promise(resolve=>{finishRead=resolve;})}];
  firmwareInput.value=String.raw`C:\fakepath\firmware.bin`;
  const originalFile=firmwareInput.files[0];
  const reading=firmwareInput.fire('change');
  for(let i=0;i<4;i++) await intervals[1]();
  assert.equal(byId('firmware-file'),firmwareInput,'polling keeps the chooser mounted');
  assert.equal(firmwareInput.files[0],originalFile,'polling preserves selected file while reading');
  assert.equal(byId('firmware-dialog').open,true,'polling does not close the upgrade dialog');
  finishRead(image.buffer);await reading;
  const selectionText=byId('firmware-selection').textContent;
  assert.match(selectionText,/firmware.bin.*v2.2/);
  assert.equal(byId('firmware-upload').disabled,false,'enable upload after validation');
  for(let i=0;i<4;i++) await intervals[1]();
  assert.equal(byId('firmware-selection').textContent,selectionText,'polling preserves file metadata');
  assert.equal(byId('firmware-upload').disabled,false);
  assert.equal(uploadRequests().length,0,'selection alone must not flash firmware');
  await byId('firmware-form').fire('submit');
  assert.equal(uploadRequests().length,0,'cancelled confirmation keeps selected firmware');
  assert.equal(byId('firmware-dialog').open,true);
  device.state='offline'; await intervals[1]();
  assert.equal(byId('firmware-upload').disabled,true,'disable upload if the device disconnects');
  await byId('firmware-form').fire('submit');
  assert.equal(uploadRequests().length,0,'offline device must not receive an upload');
  device.state='online'; await intervals[1]();
  assert.equal(byId('firmware-upload').disabled,false,'reconnection retains the file and restores upload');
  confirmation=true; rejectFirmware=true;
  await byId('firmware-form').fire('submit');
  assert.equal(byId('firmware-dialog').open,true,'failed upload can be retried');
  assert.equal(byId('firmware-selection').textContent,selectionText);
  assert.equal(byId('firmware-upload').disabled,false);
  assert.match(byId('firmware-result').textContent,/可重试/);
  rejectFirmware=false;
  let finishUpload;uploadGate=new Promise(resolve=>{finishUpload=resolve;});
  const sending=byId('firmware-form').fire('submit');
  assert.equal(byId('firmware-upload').disabled,true);
  assert.equal(firmwareInput.disabled,true,'lock file selection while uploading');
  await intervals[1]();
  const sentCount=uploadRequests().length;
  await byId('firmware-form').fire('submit');
  assert.equal(uploadRequests().length,sentCount,'prevent duplicate uploads during polling');
  finishUpload();await sending;uploadGate=null;
  assert.equal(byId('firmware-dialog').open,false);
  const uploaded=uploadRequests().at(-1);
  assert.equal(uploaded.options.method,'POST');
  assert.equal(uploaded.options.headers['Content-Type'],'application/octet-stream');
  assert.equal(uploaded.options.body,image.buffer,'send the selected image unchanged');
  // Closing or switching files before an asynchronous read completes invalidates it.
  await openFirmware();
  firmwareInput.files=[originalFile];const abandoned=firmwareInput.fire('change');
  await byId('firmware-dialog-close').fire('click');
  await openFirmware();finishRead(image.buffer);await abandoned;
  assert.equal(byId('firmware-upload').disabled,true,'stale file read cannot enable another selection');
  firmwareInput.files=[{name:'invalid.bin',size:1300,arrayBuffer:async()=>new ArrayBuffer(1300)}];
  await firmwareInput.fire('change');
  assert.equal(byId('firmware-upload').disabled,true,'invalid application remains disabled');
  assert.match(byId('firmware-result').textContent,/不是有效/);
  await byId('firmware-dialog-close').fire('click');
  confirmation=false;
  const oldOTA=device.ota;
  device.transport='ble'; device.paired=true;
  await intervals[1]();
  assert.match(byId('devices').textContent,/先通过 USB/);
  const localButton=()=>byId('devices').querySelectorAll('button').find(x=>x.dataset.firmwareSelect);
  assert.equal(localButton(),undefined);
  device.ota={...oldOTA,state:'IDLE',ble_block:512};
  await intervals[1]();
  assert.ok(localButton(),'paired BLE1 device can upgrade');
  device.upgrade={phase:'unconfirmed',pending_verification:true,target_version:'v3.2',size:1,received:1};
  await intervals[1]();
  assert.equal(localButton(),undefined);
  assert.match(byId('devices').textContent,/结束核验/);
  delete device.upgrade; delete device.transport; delete device.paired; device.ota=oldOTA;
  await intervals[1]();
  const firmwareChecks=()=>requests.filter(x=>x.url.endsWith('/update/check'));
  const onlineUpgrades=()=>requests.filter(x=>x.url.endsWith('/update/upgrade'));
  const deviceAction=action=>byId('devices').querySelectorAll('button').find(x=>x.dataset.deviceAction===action);
  assert.equal(firmwareChecks().length,0,'polling must not contact the firmware release server');
  let finishCheck;checkGate=new Promise(resolve=>{finishCheck=resolve;});
  const checking=byId('devices').fire('click',deviceAction('check-firmware'));
  await intervals[1]();
  assert.equal(deviceAction('check-firmware').disabled,true,'lock checks across polling');
  await byId('devices').fire('click',deviceAction('check-firmware'));
  assert.equal(firmwareChecks().length,1,'ignore duplicate check clicks');
  finishCheck();await checking;checkGate=null;
  assert.match(byId('devices').textContent,/最新发布 v2.2/);
  assert.ok(deviceAction('online-upgrade'),'offer a checked newer firmware');
  assert.deepEqual(JSON.parse(firmwareChecks()[0].options.body),{});
  await byId('devices').fire('click',deviceAction('online-upgrade'));
  assert.equal(onlineUpgrades().length,0,'cancelled confirmation must not download or flash');
  confirmation=true;onlineFailure=true;
  await byId('devices').fire('click',deviceAction('online-upgrade'));
  assert.match(byId('devices').textContent,/release changed/);
  onlineFailure=false;
  await byId('devices').fire('click',deviceAction('online-upgrade'));
  assert.deepEqual(JSON.parse(onlineUpgrades().at(-1).options.body),{target_version:'v2.2'});
  assert.match(byId('devices').textContent,/正在下载固件.*50%/);
  assert.ok(deviceAction('cancel-upgrade'),'download can be cancelled before serial commit');
  assert.equal(deviceAction('check-firmware').disabled,true,'no new check while an upgrade is active');
  await byId('devices').fire('click',deviceAction('cancel-upgrade'));
  assert.match(byId('devices').textContent,/已取消/);
  releaseMissing=true;
  await byId('devices').fire('click',deviceAction('check-firmware'));
  assert.match(byId('devices').textContent,/暂无已发布固件/);
  assert.equal(deviceAction('online-upgrade'),undefined);
  confirmation=false;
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
  offline=false; sessions=[{provider:'agy',session_id:'conv-1',host_label:'LOCAL',session_short_name:'S5',state:'working',cwd:'/tmp/agy-demo',last_event_at:stamp}]; await intervals[1]();
  assert.equal(byId('sessions').children.length,1);
  assert.equal(byId('sessions').querySelectorAll('img').find(x=>x.src==='/images/agy.svg')?.src,'/images/agy.svg','render AGY provider icon');
  assert.match(byId('sessions').textContent,/Antigravity/,'render Antigravity provider label');
  sessions=[]; await intervals[1]();
  assert.equal(byId('sessions').children.length,0);
  assert.equal(byId('empty').hidden,false);
  assert.equal(byId('notice').hidden,true);
  assert.equal(byId('empty-title').textContent,'还没有识别到会话');
  runtime={local:{providers:[]},sources:[],clients:[]}; await intervals[1]();
  assert.equal(byId('server-add').hidden,true,'hide unavailable source writes');
  assert.equal(byId('session-settings').hidden,true);
  // Verify Bluetooth discovery, 6-digit numeric verification dialog, wrong-PIN retry count, and wired-standby state.
  bluetoothState.adapter_state = 'unsupported';
  await intervals[1]();
  assert.equal(byId('bluetooth-scan-btn').disabled,true);
  assert.match(byId('bluetooth-notice').textContent,/适配器/);
  bluetoothState.adapter_state = 'unauthorized';
  await intervals[1]();
  assert.match(byId('bluetooth-notice').textContent,/BlueZ/);
  assert.equal(byId('bluetooth-devices').querySelectorAll('button')[0].disabled,true);
  bluetoothState.adapter_state = 'powered_on';
  await intervals[1]();
  assert.equal(byId('bluetooth-scan-btn').disabled,false);
  await byId('bluetooth-scan-btn').fire('click');
  assert.match(byId('bluetooth-scan-btn').textContent,/正在搜索/);
  const pairStartBtn = byId('bluetooth-devices').querySelectorAll('button').find(x=>x.dataset.blePair==='BLE-UUID-1');
  assert.ok(pairStartBtn,'discovered unpaired BLE device offers numeric verification pairing');
  await byId('bluetooth-devices').fire('click',pairStartBtn);
  assert.equal(byId('ble-pair-dialog').open,true);
  byId('ble-pair-code').value='12345';
  await byId('ble-pair-form').fire('submit');
  assert.match(byId('ble-pair-result').textContent,/6 位数字/,'reject incomplete PIN locally');
  byId('ble-pair-code').value='999999';
  await byId('ble-pair-form').fire('submit');
  assert.match(byId('ble-pair-result').textContent,/还剩 2 次/,'surface remaining attempts on mismatch');
  assert.equal(byId('ble-pair-dialog').open,true);
  byId('ble-pair-code').value='048219';
  await byId('ble-pair-form').fire('submit');
  assert.equal(byId('ble-pair-dialog').open,false,'close modal after SPAKE2 verification succeeds');
  assert.match(byId('bluetooth-devices').textContent,/有线连接使用中（蓝牙待命）/,'reflect wired-first standby state');
  console.log('Monitor panel behavior passed');
})().catch(error=>{console.error(error);process.exitCode=1;});
