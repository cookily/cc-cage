import { catalog, translate } from "./message-catalog.mjs";

const JOB_NAMES = new Set([
  "启动环境",
  "停止环境",
  "准备环境",
  "应用设置",
  "连接项目文件夹",
  "迁移环境目录",
  "恢复配置",
  "应用资源配置",
  "检查联网条件",
  "恢复联网",
  "应用代理节点",
  "恢复代理连接",
  "更新环境组件",
  "更新环境工具",
  "安装 Claude Desktop",
  "打开 Claude Desktop",
  "关闭 Claude Desktop",
  "重置环境与换机",
  "恢复旧环境",
  "本次操作",
]);

// Progress messages and labels the backend builds at run time
// (internal/workbench: setup_progress.go, runtime.go, guest_install.go,
// storage.go, abandoned_environment.go, token_usage.go).
const PROGRESS_TEMPLATES = [
  [/^正在准备 (.+) 镜像$/, "正在准备 {0} 镜像"],
  [/^正在准备 (.+) 安装材料$/, "正在准备 {0} 安装材料"],
  [/^正在下载 (.+) 系统镜像$/, "正在下载 {0} 系统镜像"],
  [/^正在校验 (.+) 系统镜像$/, "正在校验 {0} 系统镜像"],
  [/^正在迁移环境数据 · ([\d.]+) \/ ([\d.]+) GiB$/, "正在迁移环境数据 · {0} / {1} GiB"],
  [/^正在把旧 Ubuntu 环境原样移到 (.+) …$/, "正在把旧 Ubuntu 环境原样移到 {0} …"],
  [/^独立配置 (\S+)$/, "独立配置 {0}"],
];

// Errors that carry a value: [pattern, catalog key, indexes of values that
// are messages themselves and are localized in turn]. From internal/cage
// storage.go, internal/workbench failure_message.go, storage.go, runtime.go,
// internal/managedproxy interface.go, preflight.go and internal/vm
// stop_windows.go.
const VALUE_TEMPLATES = [
  [/^代理节点无法连通：([\s\S]+?)。(通过所选代理访问连通性检查地址也未成功[\s\S]*)$/, "代理节点无法连通：{0}。{1}", [0, 1]],
  [/^(\d+) 个出口检测服务均失败（(.+)）$/, "{0} 个出口检测服务均失败（{1}）", [1]],
  [/^服务返回 HTTP (\d+)，尚未取得可识别的具体原因$/, "服务返回 HTTP {0}，尚未取得可识别的具体原因", []],
  [/^无法核验虚拟机进程记录 (.+)$/, "无法核验虚拟机进程记录 {0}", []],
  [/^请先停止虚拟机 (.+)，再迁移环境$/, "请先停止虚拟机 {0}，再迁移环境", []],
  [/^恢复迁移：([\s\S]+)$/, "恢复迁移：{0}", [0]],
  [/^无法移走 (.+?)：([\s\S]+)$/, "无法移走 {0}：{1}", [1]],
  [/^环境存储待恢复，请在设置中恢复后继续。([\s\S]*)$/, "环境存储待恢复，请在设置中恢复后继续。{0}", [0]],
  [/^代理核心当前绑定的出口网卡（(.+)）已失效或不再是默认物理网卡（当前为 (.+)）；请重启代理核心以重新绑定$/, "代理核心当前绑定的出口网卡（{0}）已失效或不再是默认物理网卡（当前为 {1}）；请重启代理核心以重新绑定", []],
  [/^无法为候选代理探测分配本机端口：([\s\S]+)$/, "无法为候选代理探测分配本机端口：{0}", [0]],
  [/^候选代理核心启动失败：([\s\S]+)$/, "候选代理核心启动失败：{0}", [0]],
  [/^但重启内置代理核心失败：([\s\S]+)$/, "但重启内置代理核心失败：{0}", [0]],
  [/^宿主代理已退出但环境处于异常状态（(.+)），无法确认安全停止；请查看 hostagent 日志$/, "宿主代理已退出但环境处于异常状态（{0}），无法确认安全停止；请查看 hostagent 日志", []],
];

export const backendMessageKeys = [
  ...PROGRESS_TEMPLATES.map(([, key]) => key),
  ...VALUE_TEMPLATES.map(([, key]) => key),
  "代理核心当前绑定的出口网卡或节点路由接口已变化；请重启代理核心以重新绑定",
  "内置代理不支持当前系统",
  "该账号命令名已被使用，请选择其他名称",
  "账号命令名须以字母或数字开头，最多 64 个字符，可含 -、_ 和 .。不能使用纯数字、内部 ID 或保留命令。",
  // Issue #749: local proxy node validation & migration
  "本机代理端口不能用作节点。请导入原客户端的具体节点，在 Cage lite 中按中转到最终出口的顺序重新配置并应用",
  "原代理链包含本机代理端口。请导入各跳的具体节点后重建代理链",
  "节点 {0} 需要迁移：{1}",
  "节点 {0}：{1}",
  // Local relay (#595)
  "本机中转只能作为代理链第一跳",
  "本机中转已撤销，外网保持关闭",
  "请在这台电脑的 Cage lite 窗口中设置本机中转",
  "不能使用 Cage lite 自己的代理端口",
  "端口应为 1–65535",
  // Proxy state labels
  "尚未配置",
  "尚未应用",
  "代理已停止",
  "待启动环境",
  "外网未放行",
  "正在检查",
  "已联网",
  "需要迁移代理节点",
  // Proxy import, validation & skipped-node reasons
  "配置为空或超过 8 MiB",
  "无法读取订阅内容：需要 Clash/Mihomo YAML、分享链接列表或其 Base64 编码",
  "配置需要包含 1–3000 个 proxies 节点；仅含远程 provider 的配置请改为导入节点订阅链接",
  "节点名称为空或过长",
  "节点名称重复，无法确定代理链引用",
  "节点协议暂不支持",
  "Clash Verge Ninja 专用协议，无法导入，请改用标准 Mihomo 节点",
  "Clash Neo 专用协议，无法导入，请改用标准 Mihomo 节点",
  "MASQUE 协议，无法导入，请改用其他协议的节点",
  "节点服务器缺失或过长",
  "SSH 节点的 private-key 必须直接填写私钥内容，不能引用本机文件",
  "节点不能引用本机文件、网络接口或额外路由",
  "代理链必须引用同一来源中成功导入的具体节点，不能引用 DIRECT 或选择分组",
  "代理链存在循环",
  "代理链依赖的中转节点不可用或存在循环",
  "没有可导入的节点，已跳过 {0} 个；{1}",
  "分配 Claude 账号失败，原因是 {0}。解决建议：{1}。",
  "第 {0} 个节点 {1}：{2}",
  "第 {0} 个节点：{1}",
  "inline provider 设置了 override 或过滤规则，暂不支持；请展开为顶层 proxies 后再导入",
  "节点字段 {0} 存在重复写法，请仅保留一种",
  "新设备已配对。",
  "最多可同时配对 8 台设备，请先移除不需要的设备",
  "未找到已配对的设备",
  "Hysteria2 字段 {0} 无效，未忽略该字段",
  "Hysteria2 字段 {0} 与 {1} 冲突",
  "旧 WebSocket 字段仅适用于 VMess、VLESS 或 Trojan 节点",
  "旧 WebSocket 字段需要显式设置 network: ws，请核对节点传输方式",
  "WebSocket 字段 ws-opts 无效，未忽略旧字段",
  "WebSocket 字段 ws-path 无效，未忽略该字段",
  "WebSocket 字段 ws-path 与 ws-opts.path 冲突",
  "WebSocket 字段 ws-headers 与 ws-opts.headers 冲突",
  "WebSocket 请求头必须为字符串映射，未忽略该字段",
  "WebSocket 请求头无效，未忽略该字段",
  "WebSocket 请求头存在大小写不同的冲突写法",
  // Share-link errors
  "分享链接的协议暂不支持；请改用 Clash/Mihomo YAML",
  "MASQUE 分享链接缺少 ECDSA 密钥，无法导入，请改用其他协议的节点",
  "分享链接格式无效，缺少服务器、端口或凭据",
  "分享链接的伪装头类型暂不支持；请改用 Clash/Mihomo YAML",
  "分享链接的传输方式暂不支持；请改用 Clash/Mihomo YAML",
  "Trojan 分享链接的安全层暂不支持；请改用 Clash/Mihomo YAML",
  "VLESS 分享链接的 encryption 暂不支持；请改用 Clash/Mihomo YAML",
  "VLESS Reality 分享链接缺少公钥",
  "VLESS 分享链接的安全层暂不支持；请改用 Clash/Mihomo YAML",
  "VMess 分享链接不是 v2rayN 格式；请改用 Clash/Mihomo YAML",
  "VMess 分享链接的安全层暂不支持；请改用 Clash/Mihomo YAML",
  "Shadowrocket 分享链接含有暂不支持的参数；请改用 Clash/Mihomo YAML",
  "Shadowsocks 分享链接的 obfs 模式无效",
  "Shadowsocks 分享链接的插件暂不支持；请改用 Clash/Mihomo YAML",
  "Hysteria2 分享链接的混淆方式暂不支持",
  "TUIC 分享链接需要 uuid:password；TUIC v4 token 链接暂不支持",
  // Source DNS errors
  "订阅的节点 DNS 需要填写 HTTPS DoH 地址列表",
  "订阅的节点 DNS 最多支持 4 个 HTTPS DoH 地址",
  "订阅的第 {0} 个节点 DNS 需要远程 HTTPS DoH 地址，不支持用户名、密码或 # 路由参数",
  "订阅的第 {0} 个节点 DNS 端口无效",
  "多个来源对同一节点域名指定了不同 DNS，无法隔离解析；请统一这些来源的节点 DNS 或移除冲突来源，原配置已保留",
  "使用订阅节点 DNS 时，节点服务器必须是具体域名或 IP，不能包含通配符或匹配规则",
  // Proxy fetch, store, core, delay & workbench errors
  "尚未选择代理节点，请在网络与代理中添加来源并选择节点",
  "代理节点尚未应用或配置不一致，请重新应用节点；外网保持关闭",
  "订阅重定向被拒绝",
  "订阅服务器必须使用公网地址",
  "代理基础设施域名无效",
  "代理基础设施 DNS 均不可用或未返回公网 IPv4；请检查主机网络后重试，未使用系统 DNS 回退",
  "代理基础设施域名解析失败",
  "代理基础设施 DNS 响应无效",
  "代理基础设施域名没有可用公网 IPv4",
  "订阅需要完整的 HTTPS 网址，不支持地址内用户名和密码",
  "订阅网址无效",
  "订阅下载失败，请检查下载路径和服务地址",
  "订阅服务器返回 HTTP {0}",
  "订阅下载中断或超过 8 MiB",
  "代理配置无效，请恢复私有配置备份",
  "代理来源配置总大小超过 32 MiB，请减少来源或节点；原配置已保留",
  "请填写 1–100 字节的来源名称",
  "更新间隔应为 0–168 小时，0 表示手动更新",
  "节点未包含在更新中",
  "订阅更新移除或跳过了当前出口或中转节点 {0}：{1}；原配置已保留，请先应用其他节点再更新",
  "请先选择有效的最终出口",
  "代理链与最终出口不一致，请重新配置代理",
  "代理链中的节点已被移除，请重新选择；原配置已保留",
  "代理链不能重复使用同一个节点",
  "导入的代理链存在循环或缺失节点，请检查来源配置",
  "账号绑定的代理节点已移除，请重新选择",
  "请至少选择一个最终出口",
  "所选节点已不存在，请刷新列表",
  "代理端口应为 1024–65535",
  "订阅来源不存在",
  "该来源包含当前代理链中的节点，请先选择并应用其他来源的节点",
  "该来源正用于当前代理链或自动切换中转组，请先选择并应用其他路由",
  "代理链配置无效，请重新配置代理",
  "最终出口必须为单个固定节点，不能使用自动切换组",
  "自动切换中转策略无效，请选择故障转移或最低延迟",
  "自动切换中转组需要指定来源或自选节点列表",
  "多跳代理链不能重复使用同一个中转来源",
  "自动切换中转组引用的来源已被移除，请重新选择；原配置已保留",
  "多跳代理链的中转节点池存在重叠，请调整各跳范围",
  "自动切换中转组最多包含 {0} 个候选节点；请改用自选节点缩小范围",
  "自动切换中转组至少需要 2 个可用中转节点",
  "自动切换中转组没有可用的中转节点，请重新选择；原配置已保留",
  "自动切换中转组包含无效节点",
  "自动切换中转组不能包含重复节点",
  "自动切换中转组中的节点已被移除，请重新选择；原配置已保留",
  "自动切换中转组不能包含最终出口或其他固定跳节点",
  "订阅更新移除了当前自动切换中转组中的全部可用节点；原配置已保留，请先调整代理链再更新",
  "订阅更新后当前自动切换中转组无可用节点；原配置已保留，请先调整代理链再更新",
  "已更新订阅，并从自动前置移除 {0} 个已下线节点",
  "node_ids 与 hops 只能填写一个",
  "订阅节点会在更新订阅时被覆盖，请在服务商处修改；只能编辑本地导入的节点",
  "服务器地址无效，请填写 IP 地址或域名",
  "节点端口应为 1–65535",
  "节点不存在",
  "名称或更新间隔无效",
  "订阅需要完整的 HTTPS 网址",
  "本地来源需要提供新的配置内容才能更新",
  "订阅来源从订阅链接更新，不能用粘贴的内容替换",
  "正在下载节点订阅…",
  "正在验证节点配置…",
  "正在应用内置代理节点…",
  "节点已应用，正在重新检查环境出口…",
  "节点已应用；启动环境后完成联网检查",
  "代理节点已保存，外网尚未恢复；请重新检查联网条件：{0}",
  "随附的 Mihomo 核心未通过配置校验，请核对节点协议和参数；可在“设置 → 环境与恢复 → 诊断包”中导出诊断包查看校验记录；原配置已保留",
  "代理端口已被占用，请更换独立端口",
  "无法启动自带代理核心",
  "代理核心启动失败，请查看私有代理日志",
  "代理核心启动超时，请查看私有代理日志",
  "节点未载入核心；请先应用节点以载入当前列表",
  "测速超时：节点已载入核心，但 5 秒内没有收到测速地址的响应；请检查节点或上游代理",
  "测速失败：节点已载入核心，但连接节点或上游代理时出错；请检查节点或上游代理",
  "测速失败：代理核心返回 HTTP {0}",
  "测速失败：{0}",
  "代理核心未运行或无法连接；请先应用节点。{0}",
  "一次最多测速 {0} 个节点",
  "测速列表包含重复节点",
  "测速已取消",
  "代理核心操作失败（{0}）",
  "未找到可用的物理 IPv4 网卡；Cage lite 外网保持关闭，请连接网络后重试",
  "未找到带 IPv4 默认路由的物理或云主机网卡；Cage lite 外网保持关闭，请连接网络后重试",
  "未找到可用的 IPv4 出口网卡。请连接以太网、Wi-Fi 或 PPPoE 宽带；仅有虚拟网卡的 Windows 虚拟机和云主机暂不可用。Cage lite 外网保持关闭",
  "内置代理未就绪；外网保持关闭",
  "正在识别物理网卡并重新绑定代理…",
  "这份配置已经更新或不在原位置，请点击“重新检测”后再导入",
  "请在这台电脑的 Cage lite 窗口中导入本机代理配置；其他连接可手动上传配置文件",
  // Local proxy discovery & Surge
  "当前生效配置",
  "已保存的配置",
  "加密配置",
  "私有配置",
  "私有格式，无法导入；请改用服务商提供的 Clash/Mihomo 订阅",
  "本机配置",
  "配置文件使用 age 加密，Cage lite 不会解密私有配置，无法直接导入。请从原客户端或服务商导出明文 Clash/Mihomo YAML 后通过“添加来源”导入，或手动添加节点",
  "无法读取当前用户的配置目录，请重新检测或手动导入文件",
  "无法读取这份配置，请检查文件权限或改为手动导入",
  "这份配置没有可导入的节点，或格式暂不支持；请从原软件导出 Clash/Mihomo 配置",
  "这份配置没有可导入的节点；请从原软件导出含节点的 Clash/Mihomo 配置",
  "{0}。请在原软件中把节点 DNS（dns.proxy-server-nameserver）改为远程 HTTPS DoH 地址后重新导出，或在 Cage lite 中手动添加节点",
  "有 {0} 份节点列表未能从本机缓存读取，这些节点不会导入。可先在原软件中更新配置，再重新检测。",
  "这份 Surge 配置没有可导入的节点",
  "WireGuard 暂不支持",
  "缺少服务器或端口",
  "端口无效",
  "ShadowTLS 只支持与 Shadowsocks 搭配",
  "同时使用 obfs 与 ShadowTLS，暂不支持",
  "ShadowTLS v{0} 暂不支持（支持 v1～v3）",
  "Snell v{0} 暂不支持（支持 v1～v3）",
  "SSH 使用 Surge 钥匙串中的私钥，无法读取；请在 Cage lite 中手动添加 SSH 节点",
  "协议 {0} 暂不支持",
  "有 {0} 处引用了远程配置，未下载；这些节点不会导入。可在 Surge 中导出完整配置后再导入",
  "以下节点未导入：{0}",
  "{0}（{1} 个）",
  // SSH config import
  "SSH 配置已变化，请重新打开导入预览",
  "请选择 1 至 100 个 SSH 主机",
  "SSH 主机选择无效，请重新打开导入预览",
  "SSH 配置参数数量无效",
  "依赖代理、跳板机或主机名规范化，请手动配置",
  "Cage lite 无法保留此连接设置：{0}",
  "PreferredAuthentications 未包含 publickey，请手动选择认证方式",
  "包含暂不支持的连接选项：{0}",
  "IdentitiesOnly 无法通过导入保留，请手动选择认证方式",
  "主机名包含不支持的变量",
  "SSH 端口无效",
  "IdentityAgent 不能为空，请手动选择认证方式",
  "IdentityAgent 不支持变量展开，请填写完整的本机路径",
  "IdentityAgent 需要使用本机 Windows 命名管道",
  "IdentityAgent 需要使用符合系统长度限制的 Unix 套接字绝对路径",
  "主机名、用户名或端口不符合 Cage lite 连接要求",
  "最多保存 100 台远程主机，现有配置未修改",
  // Jobs & usererror
  "另一个操作仍在进行，请稍候",
  "后台正在更新，请重新打开 Cage lite。",
  "另一个操作仍在进行，请稍候：当前正在{0}。请等待完成，或先停止当前操作。",
  "正在准备…",
  "已取消",
  "设置已保存，后续操作已取消",
  "{0}失败",
  "环境已启动，联网检查未通过",
  "设置已保存，等待环境恢复",
  "已保存待验证的静态 IP，外网保持关闭",
  "设置已保存，环境已启动，联网检查未通过",
  "已取消：已被{0}替换",
  "设置已保存，后续操作已被{0}取消",
  "设置已保存，{0}",
  "准备环境",
  "应用设置",
  "迁移环境目录",
  "恢复配置",
  "恢复联网",
  "应用代理节点",
  "恢复代理连接",
  "安装 Claude Desktop",
  "打开 Claude Desktop",
  "关闭 Claude Desktop",
  "重置环境与换机",
  "本次操作",
  "{0}失败：{1}。{2}",
  "{0}失败：{1}。",
  "请检查宿主机到镜像站的网络连接，或稍后继续安装。",
  "请检查宿主机到镜像站的网络连接，或稍后继续安装；已下载的部分会保留，继续安装时从断点续传。",
  "启动前的代理出口检查未通过",
  "代理出口预检未通过，首跳状态未确定，请检查宿主机经物理网卡到首跳节点端口的连接",
  "未能取得可识别的错误原因",
  "等待响应超时",
  "无法解析服务器域名",
  "服务器证书验证未通过",
  "服务器没有返回有效的加密连接响应",
  "服务器在加密连接上返回了明文 HTTP 响应，协议或端口可能不匹配",
  "系统拒绝访问所需文件或目录",
  "所需文件或程序不存在",
  "磁盘剩余空间不足",
  "目标磁盘为只读，无法写入",
  "目标服务拒绝了连接",
  "连接在返回完整结果前中断",
  "当前网络无法到达目标服务",
  "程序提前结束（退出码 {0}），未返回可识别的原因",
  "打开“操作日志”查看失败记录；仍无法处理时，请在设置中导出诊断包。",
  "请重新检测；仍失败时导出诊断包。",
  "连接恢复后会自动重试，也可手动重新检测。",
  // Common workbench HTTP & native errors
  "本地账户尚未初始化",
  "请先解锁 Cage lite",
  "请先启动环境",
  "请先启动环境",
  "环境尚未就绪",
  "环境正在执行其他操作，请稍后重试",
  "上传窗口已关闭，请重新点击网页上传按钮",
  "每个文件不能超过 2 GB",
  "文件已移动、删除或暂时无法读取",
  "文件尚未下载完成或已不可用",
  "所选本机扩展已不可用，请刷新清单",
  "Claude Desktop 尚未启动",
  "至少保留一个 Desktop 实例，不能删除最后一个",
  "默认 Desktop 已删除，请从实例列表打开其他 Desktop",
];

function unquoteGo(raw) {
  try {
    return JSON.parse(raw);
  } catch {
    return raw.slice(1, -1);
  }
}

function translateTemplate(localize, template, ...values) {
  if (localize(template) === template) return null;
  return localize(template, ...values);
}

function localizeSkippedDetail(item, localize) {
  const match = item.match(/^第 (\d+) 个节点 ("(?:[^"\\]|\\.)*")：([\s\S]+)$/);
  if (!match) return localizeBackendMessage(item, localize);
  const name = unquoteGo(match[2]);
  const reason = localizeBackendMessage(match[3], localize);
  if (!name) {
    return translateTemplate(localize, "第 {0} 个节点：{1}", match[1], reason) ?? item;
  }
  return translateTemplate(localize, "第 {0} 个节点 {1}：{2}", match[1], name, reason) ?? item;
}

// Every catalog key with {n} placeholders is also a pattern for backend text
// built from it (fmt.Errorf, concatenation). Its values are kept as they are,
// or translated in turn when they are Chinese messages themselves.
const SHORT_BACKEND_TEMPLATES = new Set(["{0}失败：{1}", "{0}失败", "节点 {0}", "终端 {0}", "Ferry 返回 HTTP {0}", "{0}（{1} 个）"]);
let templates = { source: null, list: [] };
function catalogTemplates() {
  const source = catalog();
  if (templates.source === source) return templates.list;
  const list = [];
  for (const key of Object.keys(source)) {
    if (!/\{\d+\}/.test(key)) continue;
    // Short UI labels such as "关闭 {0}" would match unrelated backend text.
    const fixed = key.replace(/\{\d+\}/g, "").match(/\p{Script=Han}/gu)?.length ?? 0;
    if (fixed < 3 && !SHORT_BACKEND_TEMPLATES.has(key)) continue;
    const order = [];
    const pattern = key.split(/(\{\d+\})/).map(part => {
      const slot = part.match(/^\{(\d+)\}$/);
      if (slot) {
        order.push(Number(slot[1]));
        return "([\\s\\S]+?)";
      }
      return part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    }).join("");
    list.push({ key, order, pattern: new RegExp(`^${pattern}$`, "u"), weight: key.replace(/\{\d+\}/g, "").length });
  }
  // The most specific template wins.
  list.sort((a, b) => b.weight - a.weight);
  templates = { source, list };
  return list;
}

function localizeByTemplate(text, localize, skip = null) {
  for (const { key, order, pattern } of catalogTemplates()) {
    if (skip?.has(key)) continue;
    const m = text.match(pattern);
    if (!m || localize(key) === key) continue;
    const values = [];
    order.forEach((index, i) => {
      values[index] = localizeValue(m[i + 1], localize);
    });
    return localize(key, ...values);
  }
  return null;
}

// A value cut out of a sentence lacks the full stop its catalog key may have.
function localizeValue(value, localize) {
  if (!/\p{Script=Han}/u.test(value)) return value;
  const english = localizeBackendMessage(value, localize);
  if (!/\p{Script=Han}/u.test(english) || /[。；]$/u.test(value)) return english;
  const sentence = localizeBackendMessage(value + "。", localize);
  return /\p{Script=Han}/u.test(sentence) ? english : sentence.replace(/\.$/u, "");
}

// One sentence or clause ending in "。", "；" or nothing; null if it stays Chinese.
function localizePart(part, localize) {
  // The catalog's own wording of the whole sentence wins over a composed one.
  const exact = localize(part);
  if (exact !== part && !/\p{Script=Han}/u.test(exact)) return exact;
  const end = /[。；]$/u.test(part) ? part.slice(-1) : "";
  const body = end ? part.slice(0, -1) : part;
  let english = body ? localizeBackendMessage(body, localize) : "";
  if (english === body && end) english = localizeBackendMessage(part, localize);
  else if (end === "。") english = english.replace(/[.!?]?$/u, ".");
  else if (end === "；") english = english.replace(/[.;]?$/u, ";");
  return /\p{Script=Han}/u.test(english) ? null : english;
}

// Backend text joined from several known sentences at run time, such as a
// reason and the help after it ("原因。打开“操作日志”…；仍无法判断时，…。").
// A sentence is first looked up whole, since catalog entries may contain
// "；", and only then clause by clause.
function localizeSentences(text, localize) {
  const sentences = text.split(/(?<=。)/u).filter(Boolean);
  if (sentences.length < 2 && !/；./u.test(text)) return null;
  const out = [];
  for (const sentence of sentences) {
    let english = sentences.length > 1 ? localizePart(sentence, localize) : null;
    if (english === null) {
      const clauses = sentence.split(/(?<=；)/u).filter(Boolean);
      if (clauses.length < 2) return null;
      const parts = clauses.map(clause => localizePart(clause, localize));
      if (parts.includes(null)) return null;
      english = parts.join(" ");
    }
    out.push(english);
  }
  return out.join(" ");
}

// Template keys the explicit rules in localizeComposed translate themselves.
let ruleKeySet = null;
const ruleKeys = { has: key => (ruleKeySet ??= new Set(backendMessageKeys)).has(key) };

const cache = new WeakMap();
export function localizeBackendMessage(message, localize = translate) {
  if (typeof message !== "string" || !message) return message || "";
  const trimmed = message.trim();
  if (!trimmed) return message;
  const direct = localize(trimmed);
  if (direct !== trimmed) return direct;
  let known = cache.get(localize);
  if (!known || known.source !== catalog() || known.map.size > 1000) {
    known = { source: catalog(), map: new Map() };
    cache.set(localize, known);
  }
  if (known.map.has(trimmed)) return known.map.get(trimmed);
  const result = localizeComposed(trimmed, localize);
  known.map.set(trimmed, result);
  return result;
}

function localizeComposed(trimmed, localize) {
  // A whole-message template wins over the broader rules below when it leaves
  // nothing untranslated; keys those rules handle themselves are left to them.
  const whole = localizeByTemplate(trimmed, localize, ruleKeys);
  if (whole !== null && !/\p{Script=Han}/u.test(whole)) return whole;
  let m;
  if ((m = trimmed.match(/^节点 ("(?:[^"\\]|\\.)*") 需要迁移：([\s\S]+)$/))) {
    return translateTemplate(localize, "节点 {0} 需要迁移：{1}", unquoteGo(m[1]), localizeBackendMessage(m[2], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^节点 ("(?:[^"\\]|\\.)*")：([\s\S]+)$/))) {
    return translateTemplate(localize, "节点 {0}：{1}", unquoteGo(m[1]), localizeBackendMessage(m[2], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^分配 Claude 账号失败，原因是 ([\s\S]+)。解决建议：([\s\S]+)。$/))) {
    // One reason per account, joined with "；" (claude_allocation.go).
    const reasons = m[1].split("；").map((part) => localizeBackendMessage(part, localize)).join("; ");
    return translateTemplate(localize, "分配 Claude 账号失败，原因是 {0}。解决建议：{1}。", reasons, localizeBackendMessage(m[2], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^没有可导入的节点，已跳过 (\d+) 个；([\s\S]+)$/))) {
    const details = m[2].split("；").map((part) => localizeSkippedDetail(part, localize)).join("; ");
    return translateTemplate(localize, "没有可导入的节点，已跳过 {0} 个；{1}", m[1], details) ?? trimmed;
  }
  if ((m = trimmed.match(/^订阅更新移除或跳过了当前出口或中转节点 ("(?:[^"\\]|\\.)*")：([\s\S]+)；原配置已保留，请先应用其他节点再更新$/))) {
    return translateTemplate(
      localize,
      "订阅更新移除或跳过了当前出口或中转节点 {0}：{1}；原配置已保留，请先应用其他节点再更新",
      unquoteGo(m[1]),
      localizeBackendMessage(m[2], localize),
    ) ?? trimmed;
  }
  if ((m = trimmed.match(/^代理节点已保存，外网尚未恢复；请重新检查联网条件：([\s\S]+)$/))) {
    return translateTemplate(localize, "代理节点已保存，外网尚未恢复；请重新检查联网条件：{0}", localizeBackendMessage(m[1], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^订阅服务器返回 HTTP (\d+)$/))) {
    return translateTemplate(localize, "订阅服务器返回 HTTP {0}", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^测速失败：代理核心返回 HTTP (\d+)$/))) {
    return translateTemplate(localize, "测速失败：代理核心返回 HTTP {0}", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^测速失败：([\s\S]+)$/))) {
    return translateTemplate(localize, "测速失败：{0}", localizeBackendMessage(m[1], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^代理核心未运行或无法连接；请先应用节点。([\s\S]+)$/))) {
    return translateTemplate(localize, "代理核心未运行或无法连接；请先应用节点。{0}", localizeBackendMessage(m[1], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^一次最多测速 (\d+) 个节点$/))) {
    return translateTemplate(localize, "一次最多测速 {0} 个节点", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^自动切换中转组最多包含 (\d+) 个候选节点；请改用自选节点缩小范围$/))) {
    return translateTemplate(localize, "自动切换中转组最多包含 {0} 个候选节点；请改用自选节点缩小范围", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^已更新订阅，并从自动前置移除 (\d+) 个已下线节点$/))) {
    return translateTemplate(localize, "已更新订阅，并从自动前置移除 {0} 个已下线节点", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^Cage 代理核心操作失败（([^）]+)）$/))) {
    return translateTemplate(localize, "代理核心操作失败（{0}）", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^节点字段 ([^\s]+) 存在重复写法，请仅保留一种$/))) {
    return translateTemplate(localize, "节点字段 {0} 存在重复写法，请仅保留一种", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^Hysteria2 字段 ([^\s]+) 无效，未忽略该字段$/))) {
    return translateTemplate(localize, "Hysteria2 字段 {0} 无效，未忽略该字段", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^Hysteria2 字段 ([^\s]+) 与 ([^\s]+) 冲突$/))) {
    return translateTemplate(localize, "Hysteria2 字段 {0} 与 {1} 冲突", m[1], m[2]) ?? trimmed;
  }
  if ((m = trimmed.match(/^订阅的第 (\d+) 个节点 DNS 需要远程 HTTPS DoH 地址，不支持用户名、密码或 # 路由参数$/))) {
    return translateTemplate(localize, "订阅的第 {0} 个节点 DNS 需要远程 HTTPS DoH 地址，不支持用户名、密码或 # 路由参数", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^订阅的第 (\d+) 个节点 DNS 端口无效$/))) {
    return translateTemplate(localize, "订阅的第 {0} 个节点 DNS 端口无效", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^([\s\S]+)。请在原软件中把节点 DNS（dns\.proxy-server-nameserver）改为远程 HTTPS DoH 地址后重新导出，或在 Cage 中手动添加节点$/))) {
    return translateTemplate(
      localize,
      "{0}。请在原软件中把节点 DNS（dns.proxy-server-nameserver）改为远程 HTTPS DoH 地址后重新导出，或在 Cage lite 中手动添加节点",
      localizeBackendMessage(m[1], localize),
    ) ?? trimmed;
  }
  if ((m = trimmed.match(/^有 (\d+) 份节点列表未能从本机缓存读取，这些节点不会导入。可先在原软件中更新配置，再重新检测。$/))) {
    return translateTemplate(localize, "有 {0} 份节点列表未能从本机缓存读取，这些节点不会导入。可先在原软件中更新配置，再重新检测。", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^ShadowTLS v(\d+) 暂不支持（支持 v1～v3）$/))) {
    return translateTemplate(localize, "ShadowTLS v{0} 暂不支持（支持 v1～v3）", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^Snell v(\d+) 暂不支持（支持 v1～v3）$/))) {
    return translateTemplate(localize, "Snell v{0} 暂不支持（支持 v1～v3）", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^协议 ([^\s]+) 暂不支持$/))) {
    return translateTemplate(localize, "协议 {0} 暂不支持", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^有 (\d+) 处引用了远程配置，未下载；这些节点不会导入。可在 Surge 中导出完整配置后再导入$/))) {
    return translateTemplate(localize, "有 {0} 处引用了远程配置，未下载；这些节点不会导入。可在 Surge 中导出完整配置后再导入", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^以下节点未导入：([\s\S]+)$/))) {
    const items = m[1].split("；").map((part) => {
      const counted = part.match(/^([\s\S]+)（(\d+) 个）$/);
      if (!counted) return localizeBackendMessage(part, localize);
      return translateTemplate(localize, "{0}（{1} 个）", localizeBackendMessage(counted[1], localize), counted[2]) ?? part;
    }).join("; ");
    return translateTemplate(localize, "以下节点未导入：{0}", items) ?? trimmed;
  }
  if ((m = trimmed.match(/^Cage 无法保留此连接设置：([a-z0-9]+)$/))) {
    return translateTemplate(localize, "Cage lite 无法保留此连接设置：{0}", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^包含暂不支持的连接选项：([a-z0-9]+)$/))) {
    return translateTemplate(localize, "包含暂不支持的连接选项：{0}", m[1]) ?? trimmed;
  }
  if ((m = trimmed.match(/^另一个操作仍在进行，请稍候：当前正在([^。]+)。请等待完成，或先停止当前操作。$/))) {
    return translateTemplate(localize, "另一个操作仍在进行，请稍候：当前正在{0}。请等待完成，或先停止当前操作。", localize(m[1])) ?? trimmed;
  }
  if ((m = trimmed.match(/^已取消：已被(.+)替换$/))) {
    return translateTemplate(localize, "已取消：已被{0}替换", localize(m[1])) ?? trimmed;
  }
  if ((m = trimmed.match(/^设置已保存，后续操作已被(.+)取消$/))) {
    return translateTemplate(localize, "设置已保存，后续操作已被{0}取消", localize(m[1])) ?? trimmed;
  }
  if ((m = trimmed.match(/^设置已保存，([\s\S]+)$/))) {
    return translateTemplate(localize, "设置已保存，{0}", localizeBackendMessage(m[1], localize)) ?? trimmed;
  }
  if ((m = trimmed.match(/^程序提前结束（退出码 (-?\d+)），未返回可识别的原因$/))) {
    return translateTemplate(localize, "程序提前结束（退出码 {0}），未返回可识别的原因", m[1]) ?? trimmed;
  }
  // Messages with values whose detail may itself be a known message.
  for (const [pattern, key, nested] of VALUE_TEMPLATES) {
    if ((m = trimmed.match(pattern))) {
      const values = m.slice(1).map((value, index) => (nested.includes(index) ? localizeBackendMessage(value, localize) : value));
      return translateTemplate(localize, key, ...values) ?? trimmed;
    }
  }
  // Job progress the backend builds from a system name, a size or a path.
  for (const [pattern, key] of PROGRESS_TEMPLATES) {
    if ((m = trimmed.match(pattern))) {
      return translateTemplate(localize, key, ...m.slice(1)) ?? trimmed;
    }
  }
  // A template that leaves Chinese values (such as "{0}失败：{1}" with an
  // action the catalog lacks) yields to the rules below, which know the
  // whole lead ("操作失败"); it is only the last resort.
  const templated = localizeByTemplate(trimmed, localize);
  if (templated !== null && !/\p{Script=Han}/u.test(templated)) return templated;
  if ((m = trimmed.match(/^(.+)失败$/)) && JOB_NAMES.has(m[1])) {
    return translateTemplate(localize, "{0}失败", localize(m[1])) ?? trimmed;
  }
  if ((m = trimmed.match(/^([^：。]+)失败：([^。]+)。([\s\S]*)$/))) {
    const [, action, reason, next] = m;
    const translatedAction = localize(action);
    const translatedReason = localizeBackendMessage(reason, localize);
    const translatedNext = next ? localizeBackendMessage(next, localize) : "";
    if (translatedAction !== action || translatedReason !== reason || (next && translatedNext !== next)) {
      if (next) {
        return translateTemplate(localize, "{0}失败：{1}。{2}", translatedAction, translatedReason, translatedNext) ?? trimmed;
      }
      return translateTemplate(localize, "{0}失败：{1}。", translatedAction, translatedReason) ?? trimmed;
    }
  }
  // "<known message>：<detail>", such as a path or a name: translate the
  // known part and keep the detail as it is.
  if ((m = trimmed.match(/^([^：]+)：([^\p{Script=Han}]+)$/u)) && localize(m[1]) !== m[1]) {
    return `${localize(m[1])}: ${m[2]}`;
  }
  return localizeSentences(trimmed, localize) ?? templated ?? trimmed;
}
