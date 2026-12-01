# localsend-daemon

*一个刷入即用的 Magisk / KernelSU / APatch 模块，给 LocalSend 的安卓端补上它缺的那一块：后台常驻、随时可被发现的接收端。*

![release](https://img.shields.io/github/v/release/Lu-Jiejie/localsend-daemon?style=flat-square)
![platform](https://img.shields.io/badge/platform-Android%208%2B%20(root)-3ddc84?style=flat-square)
![module](https://img.shields.io/badge/Magisk%20%7C%20KernelSU%20%7C%20APatch-module-orange?style=flat-square)
![protocol](https://img.shields.io/badge/LocalSend%20protocol-v2.2-0468d7?style=flat-square)
![deps](https://img.shields.io/badge/Go-zero%20dependencies-00add8?style=flat-square)
![tests](https://img.shields.io/badge/protocol%20tests-37%2F37-brightgreen?style=flat-square)

[English](README.md) • 简体中文 • [原理](#原理) • [安装](#安装) • [验证](#验证) • [控制面板](#控制面板) • [配置](#配置) • [限制](#限制) • [构建](#构建)

LocalSend 的安卓端有个结构性问题：**它只在 App 进程活着的时候才能被找到**。前台服务是按需起停的（只在传输期间存在），所以进程一旦被冻结、进入 Doze 或被划掉，53317 端口就没了，电脑随即看不到这台手机。**本模块补的就是这一块。** 刷进 root 管理器后，一个守护进程长期占住 53317，并整体借用官方 App 的身份 —— 电脑端始终只看到同一台设备，所有设置仍然在官方 App 里改。

它不是 LocalSend 的 fork，也不是另一个传输 App：发送、界面、配置都还是官方 App 的，它只是把官方 App 底下缺的那个"常驻接收端"补齐。

## 原理

**官方 App 为什么会消失。** 它的前台服务是按需起停的（`TransferNotification` 有引用计数，只在传输时有效）。没有前台服务就没有前台优先级：缓存冻结器、App Standby、Doze 会把进程冻死或杀掉，53317 上的监听随之消失。手机 → 电脑不受影响（它主动连出去），断掉的是"电脑 → 手机"的发现。

**守护进程为什么关不掉。** `service.sh` 由 `init` 执行，用 `nohup` 拉起守护进程后自己立刻退出，于是守护进程成为 **init 的子进程（uid 0）**——它不在 Android 的 App 进程表里，冻结器、Doze、"划掉后台"都管不到它。脚本里的守护循环会在它意外退出后 5 秒内重新拉起。

**发现链路。** 电脑向 `224.0.0.167:53317` 组播 announce → 守护进程以单播 `POST /register` 应答 → 电脑回连来源 IP，设备进入列表。

> [!NOTE]
> Rust 侧没有 `MulticastLock`，熄屏后 Wi-Fi 驱动可能过滤组播。此时守护进程退化为"只发公告"，依然有效：电脑会应答每一次公告（已在真机外实测）。

**为什么是同一台设备。** 电脑端以**指纹**（App 的 `securityContext.certificateHash`）为主键，指纹相同即同一条记录。守护进程直接读 App 自己的设置文件，复用它的别名、端口、https 证书、接收 PIN、快传模式、收藏与黑白名单、接收目录、设备型号：

```
/data/data/org.localsend.localsend_app/shared_prefs/FlutterSharedPreferences.xml
```

接收目录会从 `/storage/emulated/N/…` 映射到 root 可写的 `/data/media/N/…`；型号按 App 的同一套规则取**品牌**（`Build.BRAND`，例如 `Redmi`），而不是 `ro.product.model`。

**让位。** 官方 App 打开时需要独占 53317。守护进程每 300 ms 扫一次 `/proc`，一发现 App 出现就停止监听与公告，等你划掉它再接管。整个过程设备始终是同一条记录，只是"接手的进程"换了（App 接手期间，传输按 App 的规则和确认弹窗走）。

协议范围只做 LocalSend v2.2 的接收侧——`announce`、`/register`、`/info`、`/prepare-upload`、`/upload`、`/cancel`——零第三方依赖。

## 安装

到 [Releases](https://github.com/Lu-Jiejie/localsend-daemon/releases/latest) 下载 **`localsend-daemon-v0.5.7.zip`**，在 KernelSU / Magisk / APatch 里"模块 → 从本地安装"刷入。用命令行也行：

```bash
curl -LO https://github.com/Lu-Jiejie/localsend-daemon/releases/latest/download/localsend-daemon-v0.5.7.zip
adb push localsend-daemon-v0.5.7.zip /sdcard/Download/
adb shell su -c 'ksud module install /sdcard/Download/localsend-daemon-v0.5.7.zip'        # KernelSU
adb shell su -c 'magisk --install-module /sdcard/Download/localsend-daemon-v0.5.7.zip'   # Magisk
```

想自己编译：`pwsh -File build.ps1` 会把同样的 zip 生成到 `dist/`（见[构建](#构建)）。

重启生效，或立刻启动：`su -c 'sh /data/adb/modules/localsend_daemon/service.sh'`。

> [!IMPORTANT]
> 从 v0.3.x（模块 id 为 `localsend_recv`）升级？请先在管理器里**卸载旧模块**，再装这个——id 变了，两个守护进程会抢同一个端口。官方 App 不需要常驻、也不必加电池白名单，但**必须保持安装**：别名、指纹、端口、PIN 都在它的设置里。没有 App 时守护进程会退回自己的 `config.json`，于是变成第二台设备。

## 验证

```bash
adb shell su -c 'pgrep -af localsend-daemon'                    # 在跑吗
adb shell su -c 'ss -lnpt | grep -E "5331[0-9]"'                # 端口绑上了吗（端口来自 App）
adb shell su -c 'cat /data/local/tmp/localsend-daemon.log'      # 镜像到了什么、有没有让位
# 手机浏览器打开 http://127.0.0.1:53317/
```

正常启动的日志长这样：

```
mirroring app settings from …/FlutterSharedPreferences.xml: alias="…" fingerprint=… port=53317 tls=true …
serving on :53317 (https) as "…"
```

打开官方 App，应当看到 `official app is running — standing by until it exits`；划掉它，日志回到 `taking the port back` 与 `serving on :…`。

## 控制面板

![控制面板：状态圆点与副标题、三个操作按钮、身份信息与日志](docs/control-panel.jpg)

刷入后有两个开关，背后是同一套逻辑：

- **控制面板**（KernelSU 模块页的 WebUI 入口）：副标题开头的状态圆点——绿色运行中、黄色让位给官方 App（或正在等待守护进程起来）、红色已停止或状态异常——后面跟别名、端口、型号、接收目录、PID、运行时长、最近日志，外加 **启动 / 停止 / 重启** 三个按钮和一个 **复制** 按钮（把整段日志放进剪贴板，方便直接贴进 issue）。
- **Action 按钮**（KernelSU / Magisk / APatch 都有）：点一次在"启动"和"停止"之间切换，结果直接打印在管理器里。

圆点说的是**实际情况**：面板把 pid 文件、`/proc` 扫描和配置端口上的监听检查合起来判断，所以状态文件说谎也骗不过它——旧版本刷上来的残留守护进程同样能被认出来，并在下一次"启动"时被接管。

底层是同一个 `ctl.sh`，终端里一样能用：

```bash
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh status'
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh stop'
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh start'
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh logs 60'
```

> [!NOTE]
> "停止"是运行时状态，不是持久设置：重启手机后模块照常自启（否则误停一次就永久失效，又回到原本要修的问题上）。要永久关掉就在管理器里禁用模块。停止期间官方 App 完全不受影响，只是电脑端看不到这台手机——这正是"停止"该有的语义。

守护进程把运行快照写进 `/data/adb/localsend-daemon/runtime.json`，所以面板在**停止状态下**也能显示上一次的身份、端口与接收目录。

## 配置

**只有一份配置，就是官方 App。** 别名、端口、协议、PIN、快传模式、收藏、黑白名单、接收目录全部从它读取，改动 10 秒内生效，不用重启模块。

`/data/adb/localsend-daemon/config.json` 只在两种情况下有用：App 不存在（作为兜底值），或你想临时覆盖某一项。

```json
{
    "alias": "LocalSend",
    "port": 53317,
    "download_dir": "",
    "pin": "",
    "fingerprint": "",
    "device_model": "",
    "device_type": "mobile",
    "announce_seconds": 10,
    "mirror_app": true,
    "yield_to_app": true
}
```

| 字段 | 含义 |
| --- | --- |
| `download_dir` | 留空 = 跟随 App 的"保存到文件夹"；填了则覆盖 |
| `mirror_app` | 默认 `true`。设为 `false` 就不再读 App，改用本文件的 `alias`/`port`/`fingerprint`/`pin`（电脑端会看到另一台设备） |
| `yield_to_app` | 默认 `true`。设为 `false` 则 App 运行时也不让出端口（App 就绑不上了） |
| `pin` / `alias` / `port` / `fingerprint` / `device_model` / `device_type` | 仅在 `mirror_app=false` 时使用 |
| `announce_seconds` / `app_package` / `app_prefs` / `https` / `no_multicast_listen` | 公告间隔、备选包名/路径、协议与"只公告"开关，用于非镜像模式 |

改完执行 `su -c 'pkill -f localsend-daemon'`，守护循环会自动重启它。

## 限制

- **只做接收**：发送仍然交给官方 App（同一身份，随时可用）。
- **无通知**：传输只记日志；文件不会进相册（`save_to_gallery` 走 MediaStore，只有 App 写得了）。
- **单会话**：同一时刻只接受一个发送方，与上游行为一致。发送方中途断掉的会话空闲 10 分钟后自动作废——一次半途而废的传输不会永远挡住下一次。
- **上传有边界**：只按对方声明的长度写入（对方声明 0 时上限 8 GiB），失败或被截断的上传不会在下载目录里留下残文件。
- **`quick_save=off` 无法弹窗确认**：那种模式下 App 会问"接收吗"，守护进程没有界面，未设 PIN 时只能直接拒绝（日志会写明原因）。要么把 App 设成 `on`，要么设一个 PIN。

## 构建

```powershell
pwsh -File build.ps1            # 交叉编译 linux/arm64+arm+amd64，打包 dist/localsend-daemon-v0.5.7.zip
pwsh -File build.ps1 -Test      # 附带跑协议冒烟测试（37 项）
```

产物是可刷入的模块 zip：三个静态二进制都打包在内，启动时按 ABI 选择（arm64 约 7 MB，只用 Go 标准库，无 cgo）。

## 目录

```
main.go            配置、启动、组播公告与应答、让位
server.go          v2.2 接收端点（register/info/prepare-upload/upload/cancel）
mirror.go          读 App 的 FlutterSharedPreferences，复刻身份、TLS 证书与放行规则
state.go           把运行快照写进 runtime.json，供控制面板在停止状态下显示
module/            模块骨架
  module.prop      模块元信息（id / 版本 / 描述）
  service.sh       开机入口，只调用 ctl.sh start
  ctl.sh           启动 / 停止 / 重启 / 状态 / 日志
  supervisor.sh    看门狗循环（尊重"已停止"状态）
  action.sh        管理器 Action 按钮：一键切换
  webroot/         控制面板（index.html，单文件、无外部依赖）
  uninstall.sh     停止并清理 /data/adb/localsend-daemon
test_smoke.py      协议冒烟测试（37 项：状态码、路径穿越、重名、大小校验、镜像、让位、型号）
mirror_test.go     Go 单测（接收目录映射、放行策略）
model_test.go      Go 单测（型号与 App 一致：品牌、首字母大写）
tls_check.py       用真实 settings.json 校验服务端证书与 App 指纹一致
test_ctl.sh        控制面测试：启停/切换、端口释放、让位、接管残留进程、状态文件过期
test_webui.mjs     控制面板渲染测试（node + DOM stub）：每个状态各一条、中英双语
build.ps1          交叉编译 + 模块打包
```

卸载：在 KernelSU / Magisk 里移除模块即可，`uninstall.sh` 会停掉守护循环与守护进程，并清理 `/data/adb/localsend-daemon` 和日志。**已接收的文件不会被删**，官方 App 也不受任何影响。
