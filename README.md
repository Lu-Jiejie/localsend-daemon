# localsend-recv

*让安卓设备 7×24 可被 LocalSend 发现并接收文件的最小守护进程*

![platform](https://img.shields.io/badge/platform-Android%208%2B%20(root)-3ddc84?style=flat-square)
![module](https://img.shields.io/badge/Magisk%20%7C%20KernelSU%20%7C%20APatch-module-orange?style=flat-square)
![protocol](https://img.shields.io/badge/LocalSend%20protocol-v2.2-0468d7?style=flat-square)
![deps](https://img.shields.io/badge/Go-zero%20dependencies-00add8?style=flat-square)
![tests](https://img.shields.io/badge/protocol%20tests-37%2F37-brightgreen?style=flat-square)

[原理](#原理) • [安装](#安装) • [验证](#验证) • [配置](#配置) • [限制](#限制) • [构建](#构建)

官方 LocalSend 的前台服务按需启停，进程一被冻结、进 Doze 或被划掉就丢掉 53317 端口，电脑端于是看不到这台手机。本模块用 root 守护进程常驻这个端口，并完全借用官方 App 的身份——电脑端始终只看到**同一台设备**，配置也仍然只在 App 里改。

## 原理

**官方 App 为什么会消失。** 它的前台服务按需启停（`TransferNotification` 引用计数，只在传输期间有效）。没有前台服务就没有前台优先级：缓存冻结器（cached app freezer）/ App Standby / Doze 会冻住或杀掉进程，53317 的监听随之消失。手机 → 电脑仍是单播、不受影响，断的是电脑 → 手机的发现。

**守护进程为什么关不掉。** `service.sh` 由 init 执行，`nohup` 起进程后立即退出，于是守护进程是 **init 的子进程（uid 0）**，不在 AMS 的进程表里：冻结器、Doze、划掉后台都碰不到它；脚本自带看门狗，进程没了 5 秒后重拉。

**发现链路。** 电脑向 `224.0.0.167:53317` 组播 announce → 守护进程单播回一条 `POST /register` 告诉对方"我在这" → 电脑按来源 IP 回连，设备入列表。

> [!NOTE]
> Rust 侧没有 `MulticastLock`，熄屏时组播可能被 Wi-Fi 驱动滤掉。这时守护进程退化成"只发公告"，上面的第 2、3 步照样成立（已实测），不影响被发现。

**身份为什么是同一台设备。** 电脑端以**指纹**（App 的 `securityContext.certificateHash`）为主键，指纹相同即同一条记录。守护进程直读 App 的设置文件，复用它的别名、端口、https 证书、接收 PIN、快传模式、收藏与黑白名单、接收目录、设备型号：

```
/data/data/org.localsend.localsend_app/shared_prefs/FlutterSharedPreferences.xml
```

其中接收目录会把 `/storage/emulated/N/…` 换成 root 能写的 `/data/media/N/…`；型号按 App 的规则取品牌（`Build.BRAND` 转 Pascal，如 `Redmi`），而不是 `ro.product.model`。

**让位。** 官方 App 一打开它自己要绑 53317。守护进程每 300ms 扫一次 `/proc`，发现 App 进程就关掉监听与公告、交还端口，App 划掉后再接管。期间电脑端那台设备一直在，只是接手的是 App（按 App 的规则、走 App 的通知和确认框）。

实现范围只有接收侧——LocalSend 协议 v2.2 的 `announce`、`/register`、`/info`、`/prepare-upload`、`/upload`、`/cancel`，零第三方依赖。

## 安装

```bash
adb push dist/localsend-recv-v0.3.1.zip /sdcard/Download/
adb shell su -c 'ksud module install /sdcard/Download/localsend-recv-v0.3.1.zip'        # KernelSU
adb shell su -c 'magisk --install-module /sdcard/Download/localsend-recv-v0.3.1.zip'   # Magisk
```

重启手机，或手动 `su -c 'sh /data/adb/modules/localsend_recv/service.sh'` 立即启动。

> [!IMPORTANT]
> 不用给官方 App 做后台保活，本模块不依赖它活着。但请**保留 App 本身**：别名、指纹、端口、PIN 都在它的设置里，卸载后就失去镜像源（模块回退到自己的 `config.json`，电脑端会变成另一台设备）。

## 验证

```bash
adb shell su -c 'pgrep -af localsend-recv'                 # 进程在不在
adb shell su -c 'ss -lnpt | grep -E "5331[0-9]"'           # 端口有没有监听（取自 App）
adb shell su -c 'cat /data/local/tmp/localsend-recv.log'   # 镜像到了什么、有没有在让位
# 手机浏览器：http://127.0.0.1:53317/
```

正常启动的日志：

```
mirroring app settings from …/FlutterSharedPreferences.xml: alias="…" fingerprint=… port=53317 tls=true …
serving on :53317 (https) as "…"
```

打开 App 时出现 `official app is running — standing by until it exits`，划掉后回到 `taking the port back` 与 `serving on :…`。

## 配置

**只有一份配置，就是官方 App**：别名、端口、协议、PIN、快传模式、收藏、黑白名单、接收目录全部读 App，改完 10 秒内生效，不用重启模块。

`/data/adb/localsend-recv/config.json` 只在两处用得上：官方 App 不在（镜像不到时的后备），或你想临时覆盖某个值。

```json
{
    "alias": "常驻接收",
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

| 字段 | 说明 |
| --- | --- |
| `download_dir` | 留空 = 跟随 App 的「保存到文件夹」；填了则覆盖 |
| `mirror_app` | 默认 `true`；关闭后改用本文件的 `alias`/`port`/`fingerprint`/`pin`（电脑端会变成另一台设备） |
| `yield_to_app` | 默认 `true`；关闭后 App 打开时也不交还端口（App 会绑不上端口） |
| `pin` / `alias` / `port` / `fingerprint` / `device_model` / `device_type` | 仅在 `mirror_app=false` 时生效 |
| `announce_seconds` / `app_package` / `app_prefs` / `https` / `no_multicast_listen` | 公告间隔、换包名或换路径、无镜像时的协议与"只听不发"开关 |

改完 `su -c 'pkill -f localsend-recv'`，看门狗会自动拉起新进程。

## 限制

- **不发送**：只接收；发送用官方 App（同一身份，随时可用）。
- **无通知**：接收只写日志，不弹通知、不进相册（`save_to_gallery` 走 MediaStore，只有 App 自己能登记）。
- **单活跃会话**：同一时刻只接一台设备的发送，与官方行为一致。
- **`quick_save=off` 无法弹窗确认**：App 在 `off` 模式会问"接受吗"，守护进程没有界面——没设 PIN 就直接拒绝（日志写明原因）。要收文件就把 App 改成 `on`，或设 PIN。

## 构建

```powershell
pwsh -File build.ps1            # 交叉编译 linux/arm64+arm+amd64，打包 dist/localsend-recv-v0.3.1.zip
pwsh -File build.ps1 -Test      # 顺带跑协议冒烟测试（37 项）
```

产物是可直接刷入的模块 zip：三个 ABI 的静态二进制都打进去，开机按 ABI 自动选（arm64 约 7 MB，只用 Go 标准库）。

## 目录

```
main.go            配置、启动、组播公告与应答、让位逻辑
server.go          v2.2 接收端 HTTP 处理（register/info/prepare-upload/upload/cancel）
mirror.go          读取 App 的 FlutterSharedPreferences，复刻身份、TLS 证书与放行规则
module/            模块骨架（module.prop / service.sh 开机与看门狗 / uninstall.sh 清理）
test_smoke.py      协议冒烟测试（37 项：错误码、路径穿越、重名、size 校验、镜像、让位、型号）
mirror_test.go     Go 单测（接收目录映射、放行策略）
model_test.go      Go 单测（型号与 App 一致：品牌 Pascal 化）
tls_check.py       用真实 settings.json 校验 TLS 证书与 App 指纹一致
build.ps1          交叉编译 + 打包模块 zip
```

卸载：在 KernelSU / Magisk 管理器里移除模块即可，`uninstall.sh` 会停看门狗与守护进程、清理 `/data/adb/localsend-recv` 和日志；**已接收的文件不会删**，官方 App 不受影响。
