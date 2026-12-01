# localsend-recv

让**安卓设备 7×24 可被 LocalSend 发现并接收文件**的最小守护进程（Magisk / KernelSU / APatch 模块）。

电脑端 LocalSend 只要在跑，打开「发送」页就能看到这台手机，直接选文件发过去 —— 不需要先在手机上打开官方 App。

而且它**不是**列表里的"第二台设备"：默认镜像官方 App 的身份与设置，电脑端看到的始终是同一台手机；要改别名、端口、PIN、谁能发给你，全部在**官方 App 里改**。

## 为什么这样就"关不掉"了

官方 App 收不到文件的根因是它只在**前台有传送时**才持有前台服务，进程一旦被缓存冻结器（cached app freezer）/ App Standby / Doze 冻住或杀掉，53317 端口就没了，电脑端自然看不到这台设备。

本模块跑的是 `init` 名下的**孤儿进程**（root，uid 0），不在 Android 的应用进程表里，冻结器、Doze、划掉后台都碰不到它；模块的 `service.sh` 还带一个看门狗循环，进程挂了 5 秒后自动重启。

## 镜像模式（默认开启）

电脑端识别设备的主键是**指纹**（`certificateHash`），只要指纹相同就是同一条设备记录。于是本模块直接读官方 App 的配置：

```
/data/data/org.localsend.localsend_app/shared_prefs/FlutterSharedPreferences.xml
```

并从里面继承：

| 继承项 | 说明 |
| --- | --- |
| `alias` | 电脑端显示的名字 |
| 指纹 | App 的 `securityContext.certificateHash`，与 App 完全一致 |
| 端口 / 协议 | App 的端口与 https 开关；https 时**直接用 App 自己的证书**做 TLS 服务端，指纹自然一致 |
| 接收 PIN | App 里设了 PIN 才放行 |
| 快传模式 | `off` / `on` / `paired`（只对收藏设备自动接收） |
| 收藏设备 | `paired` 模式下的白名单 |
| 网络黑/白名单 | 不匹配黑名单、且满足白名单才放行 |
| 接收目录 | App 里「保存到文件夹」选的位置（`/storage/emulated/N/…` 自动换成 root 能写的 `/data/media/N/…`） |
| 设备型号/类型 | 电脑端图标与描述所用；型号与 App 完全一致（见下） |

关于「设备型号」：官方 App 在 Android 上报的**不是** `ro.product.model`，而是品牌（`device_info_helper.dart` 里 `deviceInfo.brand.toCase(CaseStyle.pascal)`）。所以 App 里显示 `Redmi`，本模块也用 `getprop ro.product.brand` 算出 `Redmi`；如果你在 App 的高级设置里手动填了型号（`ls_device_model`），就以你的值为准。`config.json` 里的 `device_model` 在镜像模式下**不再参与**，不会出现「App 是 Redmi、后台是 23113RKC6C」这种对不上的情况。

于是：

- **不会出现两台设备** —— 同一个指纹，电脑端就一条记录（连收藏、别名、历史记录都复用）；
- **配置只在 App 里改** —— 模块没有自己的设置界面，也不需要；
- **切换无缝** —— App 和守护进程用的是同一身份、同一端口、同一张证书。

## 让位（默认开启）

官方 App 一打开，它自己要绑 53317。守护进程每 300ms 扫一次 `/proc`，发现 App 进程起来就立刻交还端口、停止公告；你把 App 划掉后，它再接管。

期间电脑端**同一台设备一直在**（身份没变），只是接手的是 App 而不是守护进程 —— 这时接收就按 App 的规则、走 App 的通知和确认框。

## 它实现了什么

只实现"当接收端"所需的部分（LocalSend 协议 v2.2）：

| 端点 | 用途 |
| --- | --- |
| 组播 announce（224.0.0.167:53317） | 让电脑端发现本设备 |
| `POST /api/localsend/v2/register` | 应答电脑端的探测 |
| `GET /api/localsend/v2/info` | 返回本机信息 |
| `POST /api/localsend/v2/prepare-upload` | 接受/拒绝一次发送，按文件发 token |
| `POST /api/localsend/v2/upload` | 接收裸字节流并写入磁盘 |
| `POST /api/localsend/v2/cancel` | 取消会话 |

零第三方依赖（Go 标准库），静态二进制约 2~3 MB。

## 构建

```powershell
pwsh -File build.ps1            # 生成 dist/localsend-recv-v0.3.0.zip
pwsh -File build.ps1 -Test      # 顺带在电脑上跑一遍协议冒烟测试（36 项）
```

产物是可直接刷入的模块 zip（arm64 / arm / amd64 三个二进制都打进去了，开机按 ABI 自动选）。

## 安装

```bash
adb push dist/localsend-recv-v0.3.0.zip /sdcard/Download/
adb shell su -c 'ksud module install /sdcard/Download/localsend-recv-v0.3.0.zip'          # KernelSU
adb shell su -c 'magisk --install-module /sdcard/Download/localsend-recv-v0.3.0.zip'     # Magisk
```

重启手机（或手动 `su -c 'sh /data/adb/modules/localsend_recv/service.sh'` 立即启动）。

## 验证

```bash
# 1. 进程在不在
adb shell su -c 'pgrep -af localsend-recv'

# 2. 端口有没有监听（端口值取自 App，默认 53317）
adb shell su -c 'ss -lnpt | grep -E "5331[0-9]"'

# 3. 守护进程自己怎么说的（能看到它镜像到了什么、有没有被让位）
adb shell su -c 'cat /data/local/tmp/localsend-recv.log'

# 4. 浏览器（手机上看）：http://127.0.0.1:53317/
```

日志里启动时应出现：

```
mirroring app settings from /data/data/org.localsend.localsend_app/shared_prefs/FlutterSharedPreferences.xml: alias="…" fingerprint=… port=53317 tls=true pin=false quickSave=paired favorites=1 …
serving on :53317 (https) as "…"
```

打开官方 App 时出现 `official app is running — standing by until it exits`，划掉 App 后回到 `official app is gone — taking the port back` 与 `serving on :…`。

## 配置：只有一份，就是 App

**没有"第二套配置"**。别名、端口、协议、PIN、快传模式、收藏、黑白名单、接收目录 —— 全部读官方 App 的设置，改 App 即可（10 秒内生效，不用重启模块）。

模块自己**不需要**任何配置文件。`/data/adb/localsend-recv/config.json` 只在两种情况下降级存在：

- 你没装 / 卸载了官方 App，镜像不到东西时，用里面的 `alias`/`port`/`fingerprint` 当后备；
- 你想临时覆盖某个值（例如把 `announce_seconds` 调小、或 `download_dir` 指到别处）。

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
| `mirror_app` | 默认 `true`。关闭后不再读 App 配置，改用自己的 `alias`/`port`/`fingerprint`/`pin`（电脑端会是另一台设备） |
| `yield_to_app` | 默认 `true`。关闭后 App 打开时也不交还端口（App 会绑不上端口） |
| `pin` / `alias` / `port` / `fingerprint` / `device_model` / `device_type` | 仅在 `mirror_app=false` 时生效 |
| `announce_seconds` | 组播公告间隔（秒），默认 10 |
| `app_package` / `app_prefs` | 需要时改读别的包 / 别的路径 |
| `https` / `no_multicast_listen` | 无镜像时的协议与"只听不发"开关 |

改完重启模块或 `su -c 'pkill -f localsend-recv'`（看门狗会自动拉起新的）。

## 已知限制

- **不做发送**：本模块只接收。发送用官方 App（同一身份，随时可用）。
- **无进度通知**：接收过程只在日志里体现，手机上不会弹通知。
- **单活跃会话**：同一时刻只接收一台设备的发送（与官方行为一致）。
- **`quick_save=off` 时无法弹窗确认**：官方 App 在 `off` 模式会问你 "接受吗"，守护进程没有界面 —— 这种情况下没设 PIN 就直接拒绝（日志会写明原因）。要收文件就把 App 改成 `on`（总是接收），或设 PIN。
- **"保存到相册"不镜像**：App 的 `save_to_gallery` 走 MediaStore，只有 App 自己能登记；文件仍然会落到接收目录里，只是不会出现在系统相册中。
- **组播接收可能被 Wi-Fi 驱动过滤**（熄屏时尤甚）：此时守护进程退化成"只发公告"，不影响被发现 —— 电脑端听到公告后会主动回连本机（已实测）。

## 卸载

在 KernelSU / Magisk 管理器里移除模块即可，`uninstall.sh` 会先停看门狗、再停守护进程，并清理 `/data/adb/localsend-recv` 与日志。**已经接收到的文件不会被删**，官方 App 也不受影响。

## 目录

```
main.go            配置、进程启动、组播公告与应答、让位逻辑
server.go          v2.2 接收端 HTTP 处理（注册/信息/prepare-upload/upload/cancel）
mirror.go          读取官方 App 的 FlutterSharedPreferences，复刻身份、TLS 证书与放行规则
module/            Magisk/KernelSU 模块骨架
  module.prop      模块元信息
  service.sh       开机脚本：按 ABI 选二进制、首启生成 config、看门狗循环
  uninstall.sh     卸载清理
test_smoke.py      协议冒烟测试（36 项：错误码/路径穿越/重名/size 校验/镜像/让位）
mirror_test.go     Go 单元测试（接收目录映射、放行策略）
model_test.go      Go 单元测试（型号与 App 一致：品牌 Pascal 化）
tls_check.py       用真实 settings.json 校验 TLS 证书与 App 指纹一致
build.ps1          交叉编译 + 打包模块 zip
```
