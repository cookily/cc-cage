import assert from "node:assert/strict";
import {mkdir} from "node:fs/promises";
import {fileURLToPath} from "node:url";
import {createWorkbench} from "./workbench-fixture.mjs";

const out=new URL("../../docs/test-reports/2026-11-08-account-scheduling/",import.meta.url);
await mkdir(out,{recursive:true});
const scheduling={mode:"balanced",switch_policy:"ask"};
let profiles=[{id:"a",label:"账号 A",email:"a@example.invalid",status:"ready",enabled:true},{id:"b",label:"账号 B",email:"b@example.invalid",status:"ready",enabled:true}];
const sid="12345678-1234-4321-aaaa-123456789abc";
const session={id:sid,workspace:"/Users/shihao/.claude-cage-workspace",title:"调度验证",terminal_available:true,desktop_terminal_id:"first",can_send:true,revision:1,account_id:"a",account_label:"账号 A",switch_policy:"ask",turns:[]};
let switchCalls=[];
const account=(route,body)=>{
  if(body.action==="policy")session.switch_policy=body.policy;
  if(body.action==="switch"){
    switchCalls.push(body);session.account_id="b";session.account_label="账号 B";session.desktop_terminal_id="second";
    session.account_switch={id:body.request_id,phase:"completed",target_label:"账号 B"};
  }
  return route.fulfill({json:{session,source_id:"12345678-1234-4321-aaaa-123456789abd",switch_policy:session.switch_policy,supported:true,candidates:[{id:"b",label:"账号 B"}]}});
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
  // The list floats over the card: opening it moves no other control
  // (2026-11-30: an in-flow list stretched the card and centered its neighbour).
  // allSettled: an animation cancelled meanwhile rejects its finished promise.
  const settled=()=>page.evaluate(()=>Promise.allSettled(document.getAnimations().map(a=>a.finished)));
  await settled();
  const before=await policy.boundingBox();
  const own=await select.boundingBox();
  await select.click();
  const list=page.getByRole("listbox",{name:"新会话分配选项"});
  await list.waitFor();await settled();
  assert.deepEqual(await policy.boundingBox(),before,"opening a list must not move the other select");
  assert.deepEqual(await select.boundingBox(),own,"opening a list must not move its own select");
  assert.ok((await list.boundingBox()).y>=own.y+own.height,"the list opens below its select");
  await select.press("Escape");
  const policyOwn=await policy.boundingBox();
  await policy.click();
  await page.getByRole("listbox",{name:"新会话切换授权选项"}).waitFor();await settled();
  assert.deepEqual(await select.boundingBox(),own,"the switch-policy list must not move the allocation select");
  assert.deepEqual(await policy.boundingBox(),policyOwn);
  await policy.press("Escape");
  await select.click();
  await select.press("End");await select.press("Enter");
  assert.equal(scheduling.mode,"sequential");
  // 账号优先顺序: 「上移」 raises 账号 B above 账号 A.
  await page.getByRole("button",{name:/^提高 .*账号 B 的优先级$/}).click();
  await page.waitForFunction(()=>/1\. .*账号 B/.test(document.querySelector(".claude-account-order")?.innerText || ""));
  assert.equal(profiles[0].id,"b");
  await policy.click();await page.getByRole("option",{name:"自动换账号继续",exact:true}).click();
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
  await phone.getByRole("button",{name:"账号 A · 换账号",exact:true}).click();
  const switchButton=phone.getByRole("button",{name:"换账号继续",exact:true});
  assert.equal(await switchButton.isDisabled(),true);
  await phone.getByRole("combobox",{name:"额度用完时"}).click();
  await phone.getByRole("option",{name:"等待原账号",exact:true}).click();
  assert.equal(session.switch_policy,"wait");
  await phone.getByRole("checkbox",{name:"允许将此会话历史交给所选账号"}).check();
  await switchButton.click();
  await phone.getByRole("button",{name:"账号 B · 换账号",exact:true}).waitFor();
  assert.equal(switchCalls.length,1);assert.equal(switchCalls[0].confirm,true);assert.equal(switchCalls[0].target,"b");
  assert.equal(switchCalls[0].continue,false,"switching must not imply task continuation");
  assert.ok(await phone.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await phone.screenshot({path:fileURLToPath(new URL("session-account-phone.png",out))});
  assert.deepEqual(errors,[]);assert.deepEqual(phoneErrors,[]);
  console.log("Scheduling: inline mouse/keyboard selection, ordering, group persistence, session authorization and explicit mobile switch passed.");
}finally{await browser.close();}
