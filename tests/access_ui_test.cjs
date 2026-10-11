// Exercise the embedded password, external access and restart controls.
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const html = fs.readFileSync(path.join(__dirname, '../internal/httpapi/index.html'), 'utf8');
const block = html.slice(html.indexOf('      // Password login and external Web access.'), html.indexOf('      // End password login and external Web access.'));
const elements = new Map();
for (const [, id] of html.matchAll(/\bid="([^"]+)"/g)) elements.set(id, {
  hidden: false, disabled: false, value: '', textContent: '', listeners: {}, open: false,
  addEventListener(type, fn) {this.listeners[type] = fn;},
  setCustomValidity(value) {this.validity = value;},
  reportValidity() {return !byId('auth-confirm').validity;},
  showModal() {this.open = true;}, close() {this.open = false;}
});
function byId(id) {assert.ok(elements.has(id), `missing element ${id}`); return elements.get(id);}
let auth = {password_set:false, authenticated:false, can_setup:true};
let status = 200;
let allowed = true;
let refreshes = 0;
let access = {external_access:false,listen:'127.0.0.1:8765',active_listen:'127.0.0.1:8765',can_configure:true,can_restart:true,restart_required:false,instance_id:'runtime-one'};
const requests = [];
const context = vm.createContext({byId, confirm:()=>allowed, refresh:async()=>refreshes++, refreshUpdate:async()=>{}, fetch:async(url, options={})=>{
  requests.push({url,options});
  if (url === '/v1/auth/logout') auth = {...auth, authenticated:false};
  if (url === '/v1/web-access' && options.method === 'PATCH') access = {...access, external_access:JSON.parse(options.body).external_access, listen:'0.0.0.0:8765', restart_required:true};
  const body = url === '/v1/auth' ? auth : url === '/v1/web-access' ? access : url === '/v1/restart' ? {status:'restarting',instance_id:'runtime-one'} : {authenticated:true};
  return {status,ok:status >= 200 && status < 300,json:async()=>body,text:async()=> 'request error'};
}});
vm.runInContext(block+'\nglobalThis.panelTest={readAuth,showAuth,renderWebAccess,getRestart:()=>({waiting:restartWaiting,instance:restartInstance})};', context);
async function fire(id, type='click') {await byId(id).listeners[type]({preventDefault(){}});}
(async()=>{
  await context.panelTest.readAuth();
  assert.equal(byId('auth-dialog').open,true);
  assert.equal(byId('panel-content').hidden,true);
  assert.equal(byId('auth-title').textContent,'设置访问密码');
  assert.equal(byId('auth-close').hidden,true);
  assert.equal(byId('auth-submit').disabled,false);
  byId('auth-password').value='password-with-spaces ';
  byId('auth-confirm').value='different';
  const before=requests.length;
  await fire('auth-form','submit');
  assert.equal(requests.length,before,'mismatched passwords must not be sent');
  byId('auth-confirm').value='password-with-spaces ';
  await fire('auth-form','submit');
  const setup=requests.find(x=>x.url==='/v1/auth/setup');
  assert.deepEqual(JSON.parse(setup.options.body),{password:'password-with-spaces '},'passwords preserve whitespace');
  assert.equal(byId('auth-dialog').open,false);
  assert.equal(byId('panel-content').hidden,false);
  assert.equal(byId('auth-password').value,'');
  assert.equal(refreshes,1);
  context.panelTest.renderWebAccess(access);
  byId('external-access').checked=true;
  await fire('external-access','change');
  await fire('service-restart');
  assert.match(byId('restart-result').textContent,/先保存/);
  await fire('web-access-form','submit');
  assert.deepEqual(JSON.parse(requests.find(x=>x.url==='/v1/web-access').options.body),{external_access:true});
  assert.match(byId('web-access-result').textContent,/重启服务/);
  allowed=false;
  const saved=requests.length;
  await fire('service-restart');
  assert.equal(requests.length,saved,'cancelled restart must not be submitted');
  allowed=true;
  await fire('service-restart');
  assert.deepEqual(JSON.parse(requests.find(x=>x.url==='/v1/restart').options.body),{});
  assert.equal(byId('service-restart').disabled,true);
  assert.equal(context.panelTest.getRestart().waiting,true);
  assert.equal(context.panelTest.getRestart().instance,'runtime-one');
  context.panelTest.renderWebAccess({...access,can_configure:false});
  assert.equal(byId('external-access').disabled,true);
  assert.match(byId('web-access-result').textContent,/-listen/);
  await fire('password-change');
  assert.equal(byId('auth-current-field').hidden,false);
  assert.equal(byId('auth-close').hidden,false);
  byId('auth-current').value='old-password'; byId('auth-password').value='new-password'; byId('auth-confirm').value='new-password';
  await fire('auth-form','submit');
  assert.deepEqual(JSON.parse(requests.find(x=>x.url==='/v1/auth/password').options.body),{password:'new-password',current_password:'old-password'});
  auth={password_set:true,authenticated:false,can_setup:false};
  await fire('panel-logout');
  assert.equal(byId('auth-title').textContent,'登录 AgentMate');
  assert.equal(byId('panel-content').hidden,true);
  assert.equal(byId('auth-confirm-field').hidden,true);
  byId('auth-password').value='wrong-password';
  status=401; await fire('auth-form','submit');
  assert.match(byId('auth-result').textContent,/密码不正确/);
  assert.equal(byId('auth-dialog').open,true);
  status=429; await fire('auth-form','submit');
  assert.match(byId('auth-result').textContent,/过于频繁/);
  status=200;
  byId('auth-dialog').close(); auth={password_set:false,authenticated:false,can_setup:false};
  await context.panelTest.readAuth();
  assert.equal(byId('auth-submit').disabled,true,'remote bootstrap must be unavailable');
  assert.match(byId('auth-help').textContent,/服务所在电脑/);
  console.log('Panel access behavior passed');
})().catch(error=>{console.error(error);process.exitCode=1;});
