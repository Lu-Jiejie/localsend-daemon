# localsend-recv

让**安卓设备 7×24 可被 LocalSend 发现并接收文件**的最小守护进程（Magisk / KernelSU / APatch 模块）。

不需要打开官方 App —— 电脑端 LocalSend 只要还在跑，打开「发送」页就能看到这台手机，直接选文件发过去，文件落到手机存储里。

## 为什么这样就"关不掉"了

官方 App 收不到文件的根因是它只在**前台有传送时**才持有前台服务，进程一旦被缓存冻结器（cached app freezer）/ App Standby / Doze 冻住或杀掉，53317 端口就没了，电脑端自然看不到这台设备。

本模块跑的是 `init` 名下的**孤儿进程**（root，uid 0），不在 Android 的应用进程表里，冻结器、Doze、划掉后台都碰不到它；模块的 `service.sh` 还带一个看门狗循环，进程挂了 5 秒后自动重启。

## 它实现了什么

只实现"当接收端"所需的部分（LocalSend 协议 v2.2，全部为明文 HTTP）：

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
pwsh -File build.ps1            # 生成 dist/localsend-recv-v0.1.0.zip
pwsh -File build.ps1 -Test      # 顺带在电脑上跑一遍协议冒烟测试（24 项）
```

产物是可直接刷入的模块 zip（arm64 / arm / amd64 三个二进制都打进去了，开机按 ABI 自动选）。

## 安装

```bash
# 手机已 root，KernelSU / Magisk 都行
adb push dist/localsend-recv-v0.1.0.zip /sdcard/Download/
# 然后在 KernelSU/Magisk 管理器里「从本地安装」这个 zip，或者：
adb shell su -c 'ksud module install /sdcard/Download/localsend-recv-v0.1.0.zip'   # KernelSU
adb shell su -c 'magisk --install-module /sdcard/Download/localsend-recv-v0.1.0.zip'  # Magisk
```

重启手机（或手动 `su -c 'sh /data/adb/modules/localsend_recv/service.sh'` 立即启动）。

## 验证

```bash
# 1. 进程在不在
adb shell su -c 'pgrep -af localsend-recv'

# 2. 端口有没有监听
adb shell su -c 'ss -lnpt | grep 53317'

# 3. 守护进程自己怎么说的
adb shell su -c 'cat /data/local/tmp/localsend-recv.log'

# 4. 浏览器（手机上看）：http://127.0.0.1:53317/
```

然后在电脑上打开 LocalSend → 发送 → 设备列表里应该出现别名 **常驻接收**（可改），选文件发过去即可。

发一个文件试一下，日志里会出现 `session ...: 1 file(s)` / `saved "xxx" -> ...`。

## 配置

首次启动会生成 `/data/adb/localsend-recv/config.json`：

```json
{
    "alias": "常驻接收",
    "port": 53317,
    "download_dir": "/data/media/0/Download/LocalSend",
    "pin": "",
    "fingerprint": "",
    "device_model": "Pixel 8",
    "device_type": "mobile",
    "announce_seconds": 10
}
```

| 字段 | 说明 |
| --- | --- |
| `alias` | 电脑端列表里显示的名字 |
| `port` | 监听端口，默认 53317（LocalSend 默认端口） |
| `download_dir` | 接收目录。默认走 `/data/media/0/...` 以绕开 FUSE 层权限问题 |
| `pin` | 非空则要求发送方输入 PIN（**建议设**，否则同一局域网任何人都能往你手机塞文件） |
| `fingerprint` | 设备指纹，首次运行随机生成后固定，别改（改了电脑端会多出一台设备） |
| `device_model` / `device_type` | 设备信息，`device_type` 取 `mobile` / `desktop` / `web` / `headless` / `server` |
| `announce_seconds` | 组播公告间隔（秒）。默认 10 |

改完重启模块或 `su -c 'pkill -f localsend-recv'`（看门狗会自动拉起新的）。

## 和官方 App 共存（重要）

本模块占用 **53317**，官方 App 默认也用 53317 —— 两个进程不能同时占同一个端口。推荐做法：

1. 本模块用 53317（常驻身份，别名可设成 `手机·常驻`）；
2. 官方 App 把端口改成 **53318**（设置 → 网络 → 端口，需要先打开"高级选项"），这样你想用官方 App 的界面发送时照样能用。

电脑端设备列表里就会出现同一台手机的两条记录，按别名区分即可。

## 已知限制

- **明文 HTTP，无 TLS**：本机没有客户端证书，故不响应只支持 HTTPS 的对端。局域网内可接受；跨不可信网络请勿使用。
- **无进度通知**：接收过程只在日志里体现，手机上不会弹通知。
- **单活跃会话**：同一时刻只接收一台设备的发送（与官方行为一致）。
- **组播接收可能被 Wi-Fi 驱动过滤**（熄屏时尤甚）：此时守护进程退化成"只发公告"，不影响被发现——电脑端听到公告后会主动回连本机（已实测）。
- **不做发送**：本模块只接收。发送请用官方 App（建议配上面的端口方案）。

## 卸载

在 KernelSU / Magisk 管理器里移除模块即可，`uninstall.sh` 会先停看门狗、再停守护进程，并清理 `/data/adb/localsend-recv` 与日志。**已经接收到的文件不会被删。**

## 目录

```
main.go            配置、进程启动、组播公告与应答
server.go          v2.2 接收端 HTTP 处理（注册/信息/prepare-upload/upload/cancel）
module/            Magisk/KernelSU 模块骨架
  module.prop      模块元信息
  service.sh       开机脚本：按 ABI 选二进制、首启生成 config、看门狗循环
  uninstall.sh     卸载清理
test_smoke.py      协议冒烟测试（24 项，含错误码/路径穿越/重名/PIN/size 校验）
build.ps1          交叉编译 + 打包模块 zip
```
