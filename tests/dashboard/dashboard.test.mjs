import {readFileSync} from 'node:fs';
import vm from 'node:vm';
import test from 'node:test';
import assert from 'node:assert/strict';

// Exercise the script shipped in the embedded dashboard without external dependencies.
const source = readFileSync('internal/master/dashboard.html', 'utf8').match(/<script>([\s\S]*?)<\/script>/)[1];
function dashboard(hostname = 'localhost') {
  const elements = new Map(), listeners = {}, calls = [];
  const document = {
    activeElement: null,
    getElementById(id) { if (!elements.has(id)) elements.set(id, {innerHTML:'',style:{},classList:{toggle(){}}}); return elements.get(id); },
    querySelectorAll() { return []; },
    addEventListener(name, fn) { listeners[name] = fn; },
  };
  const context = vm.createContext({document,location:{hostname},console,Date,JSON,
    confirm:()=>true,setInterval(){},
    fetch:async(path,options)=>{ calls.push({path,options}); return {ok:false,status:503,json:async()=>({error:'Unavailable'})}; },
  });
  vm.runInContext(source, context);
  calls.length = 0;
  context.state.projects = [{name:'app',config:{repo_url:'https://github.com/example/app.git',deployment_type:'git'},last_deploy:{last_tag:'v2'}}];
  return {context,calls,elements,listeners};
}
function reply(body, ok = true) { return {ok,status:ok?200:502,json:async()=>body}; }

test('loads paginated GitHub tags and selects an older release for rollback', async()=>{
  const {context:c,calls,listeners,elements} = dashboard();
  c.fetch=async(path)=>{calls.push({path});return reply({tags:[{name:path.includes('page=2')?'v1':'v2'}],page:path.includes('page=2')?2:1,has_more:!path.includes('page=2')});};
  await c.loadTags('app',false);await c.loadTags('app',true);
  assert.equal(calls[1].path,'api/projects/app/tags?page=2');
  listeners.change({target:{classList:{contains:()=>true},dataset:{project:'app'},value:'v1'}});
  assert.match(elements.get('view-projects').innerHTML,/Roll back to selected tag/);
  assert.match(elements.get('view-projects').innerHTML,/v2 \(current\)/);
});
test('confirmation cancellation makes no request; acceptance submits selected tag and expected version',async()=>{
  const {context:c,calls}=dashboard();
  c.confirm=()=>false;await c.requestDeployment('app','v1',false);assert.equal(calls.length,0);
  c.confirm=()=>true;c.fetch=async(path,options)=>{calls.push({path,options});return reply({status:'running',tag:'v1'});};
  await c.requestDeployment('app','v1',false);
  assert.equal(calls[0].options.method,'POST');assert.equal(calls[0].options.headers['X-Beacon-Action'],'deploy');
  assert.deepEqual(JSON.parse(calls[0].options.body),{tag:'v1',follow_latest:false,expected_tag:'v2',confirmed:true});
  assert.match(c.deploymentControls(c.state.projects[0]),/Deploying v1/);
});
test('polling displays success, the persisted pin and resume action',async()=>{
  const {context:c}=dashboard();c.state.projects[0].last_deploy.operation={status:'running',tag:'v1'};
  c.fetch=async()=>reply({last_tag:'v1',pinned_tag:'v1',operation:{status:'succeeded',message:'Deployment completed.'}});
  await c.refreshDeployments();const html=c.deploymentControls(c.state.projects[0]);
  assert.match(html,/Pinned v1/);assert.match(html,/Resume automatic updates/);assert.match(html,/Deployment completed/);
});
test('GitHub errors are visible without deploying',async()=>{
  const {context:c,calls}=dashboard();c.fetch=async(path,options)=>{calls.push({path,options});return reply({error:'GitHub denied the request'},false);};
  await c.loadTags('app',false);assert.match(c.deploymentControls(c.state.projects[0]),/GitHub denied the request/);
  assert.equal(calls.length,1);assert.equal(calls[0].options,undefined);
});
test('tag markup is escaped and deployment controls are restricted to localhost',()=>{
  const {context:c}=dashboard();c.state.tagPages.app={tags:[{name:'<img src=x onerror=alert(1)>'}]};
  const html=c.deploymentControls(c.state.projects[0]);assert.doesNotMatch(html,/<img/);assert.match(html,/&lt;img/);
  const remote=dashboard('example.com').context;const remoteHTML=remote.deploymentControls(remote.state.projects[0]);
  assert.match(remoteHTML,/SSH port forward/);assert.doesNotMatch(remoteHTML,/data-deploy-action/);
});
