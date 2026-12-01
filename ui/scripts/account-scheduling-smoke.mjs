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
    return route.fulfill({json:{accounts:profiles,scheduling,detection_status:"signed_out"}});
  });

  const starts=[];
  await page.route("**/api/terminals",async route=>{
    const body=route.request().postDataJSON();
    if(!body)return route.fallback();
    starts.push(body);
    return route.fulfill({json:{id:"login-1",title:"登录",kind:body.kind,background_login:true}});
  });
  Object.assign(state.status,{ready:true,vm_running:true,account_desktops_supported:true});
  await page.reload();
  await page.getByRole("button",{name:"Claude 账号管理",exact:true}).click();
  // 均衡分配 opens a menu under the button; focus starts on the checked item.
  await page.getByRole("button",{name:"均衡分配",exact:true}).click();
  const menu=page.getByRole("menu",{name:"新会话分配",exact:true});
  await menu.getByRole("menuitemradio",{name:"均衡分配",exact:true,checked:true}).waitFor();
  await page.waitForFunction(()=>document.activeElement?.getAttribute("aria-checked")==="true");
  await page.keyboard.press("ArrowDown");await page.keyboard.press("Enter");
  await menu.getByRole("menuitemradio",{name:"按列表顺序优先",exact:true,checked:true}).waitFor();
  assert.equal(scheduling.mode,"sequential");
  await menu.getByRole("menuitem",{name:"提高 账号 B 的优先级",exact:true}).click();
  await page.waitForFunction(()=>document.querySelector("article.claude-profile")?.getAttribute("aria-label")==="账号 B");
  assert.equal(profiles[0].id,"b");
  await menu.getByRole("menuitemradio",{name:"自动换账号继续",exact:true}).click();
  await menu.getByRole("menuitemradio",{name:"自动换账号继续",exact:true,checked:true}).waitFor();
  assert.equal(scheduling.switch_policy,"allow");
  // Only one toolbar menu at a time: 添加账号 closes 均衡分配.
  await page.getByRole("button",{name:"添加账号",exact:true}).click();
  const add=page.getByRole("menu",{name:"添加账号",exact:true});
  await add.waitFor();
  assert.equal(await page.getByRole("menu").count(),1);
  await add.getByRole("menuitemradio",{name:"跟随环境出口",exact:true,checked:true}).waitFor();
  await add.getByRole("menuitemradio",{name:"测试节点",exact:true}).click();
  await add.getByRole("menuitem",{name:"开始授权",exact:true}).click();
  await page.getByText("正在等待 Claude 授权…").waitFor();
  assert.equal(await page.getByRole("menu").count(),0);
  assert.deepEqual(starts,[{kind:"claude-login",background_login:true,login_proxy_node:"fixture-node",login_proxy_via:""}]); // "" is off: left out, the draft would keep its 前置
  await page.getByRole("button",{name:"顺序优先",exact:true}).click();
  await menu.waitFor();
  await page.keyboard.press("Escape");
  assert.equal(await page.getByRole("menu").count(),0);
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
  console.log("Scheduling: menu mouse/keyboard selection, one menu at a time, add-account exit, ordering, group persistence, session authorization and explicit mobile switch passed.");
}finally{await browser.close();}
