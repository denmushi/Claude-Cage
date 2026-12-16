import assert from "node:assert/strict";
import {mkdir} from "node:fs/promises";
import {fileURLToPath} from "node:url";
import {createWorkbench} from "./workbench-fixture.mjs";

const out=new URL("../../docs/test-reports/2026-11-08-account-scheduling/",import.meta.url);
await mkdir(out,{recursive:true});
// The account panel scales in. Measure only after its opening animation.
async function settledBox(control) {
  await control.evaluate(async node=>{
    const animations=document.getAnimations().filter(a=>
      a.effect?.target?.contains(node) && Number.isFinite(a.effect.getComputedTiming().endTime));
    await Promise.allSettled(animations.map(a=>a.finished));
  });
  return control.boundingBox();
}
const scheduling={mode:"balanced",switch_policy:"ask"};
let profiles=[{id:"a",label:"账号 A",email:"a@example.invalid",status:"ready",enabled:true},{id:"b",label:"账号 B",email:"b@example.invalid",status:"ready",enabled:true}];
const sid="12345678-1234-4321-aaaa-123456789abc";
const session={id:sid,workspace:"/Users/shihao/.claude-cage-workspace",title:"调度验证",terminal_available:true,desktop_terminal_id:"first",can_send:true,revision:1,account_id:"a",account_label:"账号 A",switch_policy:"ask",turns:[]};
const switchCalls=[];
let candidates=[{id:"c",label:"账号 C"},{id:"b",label:"账号 B"}];
let sourceID="12345678-1234-4321-aaaa-123456789abd";
const saving=Promise.withResolvers();
const account=async(route,body)=>{
  if(body.action==="policy"){
    await saving.promise;
    session.switch_policy=body.policy;
  }
  if(body.action==="switch"){
    switchCalls.push(body);session.account_id="b";session.account_label="账号 B";session.desktop_terminal_id="second";
    session.account_switch={id:body.request_id,phase:"completed",target_label:"账号 B"};
  }
  return route.fulfill({json:{session,source_id:sourceID,switch_policy:session.switch_policy,supported:true,candidates}});
};
const fixture=await createWorkbench();
const {browser,page,state,errors}=fixture;
try{
  await page.route("**/api/claude-accounts*",async route=>{
    const body=route.request().postDataJSON();
    if(body?.action==="scheduling"){
      Object.assign(scheduling,body.scheduling);
      if(body.order)profiles=body.order.map(id=>profiles.find(a=>a.id===id));
    }
    if(body?.action==="update")Object.assign(profiles.find(a=>a.id===body.id),body);
    return route.fulfill({json:{accounts:profiles,scheduling,detection_status:"offline"}});
  });

  await page.getByRole("button",{name:"Claude 账号管理",exact:true}).click();
  await page.getByRole("button",{name:"均衡分配",exact:true}).click();
  const select=page.getByRole("combobox",{name:"新会话分配",exact:true});
  const policy=page.getByRole("combobox",{name:"新会话切换授权",exact:true});
  const before=await settledBox(policy);
  await select.press("Enter");
  await page.getByRole("option",{name:"均衡分配",selected:true}).waitFor();
  assert.deepEqual(await policy.boundingBox(),before,"opening the list moved the next control");
  await select.press("Escape");
  assert.ok(await select.evaluate(node=>node===document.activeElement));
  assert.deepEqual(await policy.boundingBox(),before);
  await select.click();
  await select.press("End");await select.press("Enter");
  await page.getByRole("button",{name:"顺序优先",exact:true}).waitFor();
  assert.equal(scheduling.mode,"sequential");
  assert.ok(await select.evaluate(node=>node===document.activeElement),"saving the assignment lost keyboard focus");
  const priorityHandle = {name:"账号优先顺序 · 账号 B", exact:true};
  await page.getByRole("button",priorityHandle).press("ArrowUp");
  await page.getByRole("article").first().getByRole("button",priorityHandle).waitFor();
  assert.equal(profiles[0].id,"b");
  await policy.click();await page.getByRole("option",{name:"额度耗尽后自动接续",exact:true}).click();
  assert.equal(scheduling.switch_policy,"allow");
  const accountA = page.getByRole("article",{name:"账号 A",exact:true});
  await accountA.getByRole("button",{name:"设置",exact:true}).click();
  await accountA.getByRole("textbox",{name:"账号 A 的接续分组"}).fill("本人账号");
  await accountA.getByRole("button",{name:"保存",exact:true}).click();
  assert.equal(profiles.find(a=>a.id==="a").handoff_group,"本人账号");
  await page.screenshot({path:fileURLToPath(new URL("scheduling-desktop.png",out))});
  await page.reload();
  await page.getByRole("button",{name:"Claude 账号管理",exact:true}).click();
  await page.getByRole("button",{name:"顺序优先",exact:true}).waitFor();

  const phoneContext=await browser.newContext({viewport:{width:390,height:844},isMobile:true,hasTouch:true,userAgent:"CageMobile/1"});
  const phone=await phoneContext.newPage();
  const phoneErrors=[];phone.on("pageerror",e=>phoneErrors.push(e.message));
  await phone.route("**/api/**",async route=>{
    const path=new URL(route.request().url()).pathname;const body=route.request().postDataJSON();
    if(path.endsWith("/account"))return account(route,body);
    if(path.endsWith("/projects"))return route.fulfill({json:{host:"测试电脑",ready:true,shared_sessions:true,projects:[{path:session.workspace,name:".claude-cage-workspace"}]}});
    if(path.endsWith("/sessions"))return route.fulfill({json:{sessions:[session]}});
    return route.fulfill({json:session});
  });
  await phone.goto((process.env.CAGE_UI_URL || "http://127.0.0.1:5198")+"/mobile.html");
  const drawer=phone.getByRole("dialog",{name:"工作区侧栏"});
  await drawer.waitFor();
  const folder=drawer.getByRole("button",{name:"项目 .claude-cage-workspace",exact:true});
  if(await folder.getAttribute("aria-expanded")==="false")await folder.click();
  await phone.getByRole("button",{name:"调度验证",exact:true}).click();
  const binding=phone.getByRole("button",{name:"账号 A · 会话绑定",exact:true});
  await binding.click();
  const switchButton=phone.getByRole("button",{name:"切换并恢复历史",exact:true});
  assert.equal(await switchButton.isDisabled(),true);
  const authorization=phone.getByRole("combobox",{name:"此会话切换授权"});
  const target=phone.getByRole("combobox",{name:"接续账号"});
  const targetBox=await settledBox(target);
  await authorization.press("Enter");
  await phone.getByRole("option",{name:"每次询问",selected:true}).waitFor();
  assert.deepEqual(await target.boundingBox(),targetBox);
  await authorization.press("Escape");
  assert.ok(await authorization.evaluate(node=>node===document.activeElement));
  assert.deepEqual(await target.boundingBox(),targetBox);
  await authorization.click();
  await phone.getByRole("option",{name:"始终等待原账号",exact:true}).click();
  await phone.getByRole("combobox",{name:"此会话切换授权",disabled:true}).waitFor({timeout:3000});
  await phone.keyboard.press("Enter");
  assert.equal(await phone.getByRole("listbox").count(),0,"the menu reopened during a pending save");
  saving.resolve();
  await authorization.getByText("始终等待原账号").waitFor({timeout:3000});
  assert.equal(session.switch_policy,"wait");
  assert.ok(await authorization.evaluate(node=>node===document.activeElement),"saving the policy lost focus");
  await phone.touchscreen.tap(8,814);
  await authorization.waitFor({state:"hidden"});
  await binding.tap();
  await authorization.press("Escape");
  await authorization.waitFor({state:"hidden"});
  assert.ok(await binding.evaluate(node=>node===document.activeElement));
  await binding.tap();
  await target.tap();
  await phone.getByRole("option",{name:"账号 B",exact:true}).tap();
  assert.equal(await target.evaluate(node=>node.value),"b");
  assert.equal(switchCalls.length,0);
  assert.equal(await switchButton.isDisabled(),true);
  const consent=phone.getByRole("checkbox",{name:"允许将此会话历史交给所选账号"});
  await consent.check();
  candidates=[{id:"c",label:"账号 C"}];
  await phone.waitForFunction(el=>el.textContent.includes("账号 C"),await target.elementHandle());
  assert.equal(await consent.isChecked(),false,"a replacement account must not inherit consent");
  assert.equal(await switchButton.isDisabled(),true);
  await consent.check();
  sourceID="22345678-1234-4321-aaaa-123456789abd";
  session.account_label="账号 D";
  session.account_id="d";
  await phone.getByRole("button",{name:"账号 D · 会话绑定",exact:true}).waitFor();
  assert.equal(await consent.isChecked(),false,"a different source must require consent");
  candidates=[{id:"b",label:"账号 B"}];
  await phone.waitForFunction(el=>el.textContent.includes("账号 B"),await target.elementHandle());
  assert.equal(switchCalls.length,0);
  await consent.check();
  await switchButton.click();
  await phone.getByRole("button",{name:"账号 B · 会话绑定",exact:true}).waitFor();
  assert.equal(switchCalls.length,1);assert.equal(switchCalls[0].confirm,true);assert.equal(switchCalls[0].target,"b");
  assert.equal(switchCalls[0].continue,false,"switching must not imply task continuation");
  assert.ok(await phone.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await phone.screenshot({path:fileURLToPath(new URL("session-account-phone.png",out))});
  assert.deepEqual(errors,[]);assert.deepEqual(phoneErrors,[]);
  console.log("Scheduling: anchored lists, mouse, touch, keyboard focus, ordering, group persistence, session authorization and explicit mobile switch passed.");
}finally{await browser.close();}
