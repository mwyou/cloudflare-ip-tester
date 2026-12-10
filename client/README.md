# cloudflare-ip-tester

窗口顶部的 **WARP** 和 **CDN** 共用一个客户端。Windows 使用原生窗口，安卓在手机本机测速，Docker 在容器所在主机测速。

## Windows x64

在仓库的 Client builds 工作流中打开一次成功的 main 构建，从 Artifacts 下载 `cloudflare-ip-tester-windows-x64`，解压后双击 `cloudflare-ip-tester.exe`。已有设备和设置从当前用户的 `%LOCALAPPDATA%\WarpEndpoint` 读取。按 F10 可打开应用菜单，WireGuard 配置和 CDN 结果文件也可以直接拖进主窗口。[Windows 构建](https://github.com/mwyou/cloudflare-ip-tester/actions/workflows/client.yml?query=branch%3Amain)

从源码构建时，在 Windows x64 安装 Go 1.26.x，进入仓库的 `client` 目录运行以下 PowerShell 命令。

```powershell
go build -buildvcs=false -trimpath -ldflags '-s -w -H=windowsgui' -o dist/cloudflare-ip-tester.exe .
.\dist\cloudflare-ip-tester.exe
```

## Android ARM64

支持 Android 8.0 及以上。已有 APK 可直接侧载。自行构建需要 Windows、Go 1.26.x、JDK 21、Android SDK Platform 35 和 Build Tools 35.0.0。打包脚本读取 `JAVA_HOME` 和 `ANDROID_HOME`，支持传入 `-Jdk` 和 `-Sdk`。从 `client` 目录运行以下命令。更新已安装的 APK 时需使用原来的签名密钥。

```powershell
New-Item -ItemType Directory -Force dist | Out-Null
if (!(Test-Path "$env:USERPROFILE\.android\debug.keystore")) {
    New-Item -ItemType Directory -Force "$env:USERPROFILE\.android" | Out-Null
    keytool -genkeypair -keystore "$env:USERPROFILE\.android\debug.keystore" -alias androiddebugkey -keyalg RSA -keysize 2048 -validity 10000 -storepass android -keypass android -dname "CN=Android Debug"
}
.\android\package.ps1 -OutputApk dist/cloudflare-ip-tester-android-arm64.apk
```

## Docker

从仓库的 `client` 目录构建并启动。支持 Linux amd64 和 arm64。

```sh
docker compose up -d --build
docker compose logs --tail=10 studio
```

在 Docker 宿主机打开日志中的登录链接。默认监听宿主机回环地址的 8787 端口，每次启动生成访问口令。要使用固定口令，在同目录 `.env` 设置 `WARP_ACCESS_TOKEN`，重建容器后在登录页输入口令。要在局域网访问，将 Compose 的映射改为 `服务器局域网IP:8787:8787`。设备凭据、命名设置和 DNS 监控状态保存在映射到容器 `/data` 的命名卷中。

## 测速和导出

- WARP 页可以先选协议与地址族，再点“测全库延迟”。每个选中的地址族自动选前 10 个有 ICMP 回应的 IP。切到 IPv4 或 IPv6 排行榜，可勾选任意入口，或填写数量追加候选。
- Windows 在“连接设置”选择 WireGuard、MASQUE H3 或 MASQUE H2，再点“注册设备”。“设备管理”可以新增设备、注销并删除设备、导入 WireGuard 配置或单测签发入口。已有 `.conf` 也可拖到 EXE 上启动，导入的配置仅供本次使用。安卓和 Docker 版通过“使用已有 WireGuard 配置”选择文件。
- Windows 的“候选入口 → 验证设置”可以选 1、3 或 5 轮，设置单次超时，决定连通后是否测下载速度。点“验证候选入口”后可以在右侧按下载速度、隧道延迟、成功率或综合表现排序。在 IPv4 或 IPv6 排行榜点“单测所选 IP”会验证该 IP 的所选端口，在隧道结果里点“重测此项”会复测该行的 IP 和端口。
- 在隧道结果表里勾选一条或多条通过的入口，可复制 IP 和端口，或导出 OpenClash YAML。打开“节点命名”可填写四段名称与连接符。“预览原始节点”可在测速前生成 YAML，预览区会标明“未验证”。
- “注销并删除”会向 Cloudflare 注销已注册的设备，然后清理本机凭据。请求失败会保留记录供重试。删完所有设备后再次新增，从设备 1 开始。
- CDN 页可以直接用内置 CFST 测试，也可以导入 CFST CSV、本软件导出的 CSV 或上游服务的 `status.json`。排行榜按 Mbps 从高到低排列，同速时优先低延迟。Windows 和安卓分别测电脑、手机所在的网络，Docker 测服务器的网络。
- 在 CDN 排行榜首列逐行勾选，可跨行选择、全选或清除勾选。“复制所选 IP”按当前排名每行复制一个地址。“导出所选 CSV”只包含勾选行的 IP、延迟、下载速度和机房。单测同一个 IP 后即使名次变化，仍按地址保留勾选。
- 对于已有的 36963 端口 CDN 服务，可在 CDN 页导入 `status.json`，或在启动客户端前设置 `CDN_SERVICE_URL=http://服务地址:36963` 后点“读取测速服务”。Docker 可在 `.env` 设置该变量，再运行 `docker compose up -d`。服务地址需能从客户端进程所在网络访问。导入内容包括 IP、延迟、下载速度和机房。双模块客户端的 DNS 监控计划在“Cloudflare DNS”中设置。
- Windows 版采用浅色新拟物界面。标题、按钮和说明使用标准字宽的思源黑体 Medium，IP、端口、结果表和 YAML 使用等宽的思源黑体 HW。文字平滑跟随系统。在右上角的“菜单 → 拟物外观”可以查看 Windows 实际使用的界面字体、切换为全界面等宽，或调整阴影和字号。“节点命名”可以修改四段名字和连接符。安卓版和 Docker 版通过页面底部的“外观设置”调整显示。

## Cloudflare DNS

1. 在 CDN 页打开“Cloudflare DNS”。Windows 点“DNS 设置…”，Docker 和安卓点开同名折叠区。填写完整域名、记录类型 A（IPv4）或 AAAA（IPv6）及 API Token。Token 需要目标 Zone 的 DNS 读取和编辑权限。填入 Zone ID 可直接定位该 Zone，留空自动查找时还需 Zone Read。
2. 选择要维护的记录数。可指定 1 至 10 条。填 0 时沿用当前同名同类型的记录数，无记录时建 3 条。一次维护一个域名的一种记录类型，写入的记录使用仅 DNS（灰云）、TTL 60 秒。默认达标条件为延迟不超过 100 ms、下载带宽大于 30 Mbps。
3. 点“保存设置”。点“立即检查并更新”会执行一次完整检查并按结果写入。勾选定时更新并保存后，会从保存时起安排下次检查。可设 1 至 1440 分钟的间隔和以秒计的随机波动，默认每 60 分钟、波动为 0。
4. 自动任务先测当前记录。当前地址、数量和记录属性均符合设置就保留，有缺口时再用 CFST 优选候选，合并去重，按下载速度降序、同速按延迟升序选取足量达标 IP。写入前重新读取记录，写完再次核对。测速失败、合格数量不足或检测到外部修改时，界面会显示原因。
5. 在 Windows 的“记录与步骤…”或网页的 DNS 折叠区，可分别读取 DNS、检测当前 IP、优选新 IP、综合排序和写入 DNS。可查看当前检测、新 IP 和综合排序的结果，单独重测一行也会更新已有排序。历史默认保留两次 IP 变更前后的地址，可设为 0 至 10 份。

Docker 在容器里运行定时任务，关掉浏览器后仍会检查。设置、下次计划、最近的 DNS 测速结果和变更历史保存在 `/data` 卷中，重建容器时沿用同一卷即可恢复。Windows 的任务随应用运行。安卓的任务需要应用进程存活，关闭应用或被系统回收后会暂停。重新打开后会检查到期的计划。

Docker 可在界面中设置凭据，也可通过 `.env` 传入 `CF_API_TOKEN`、`CF_DOMAIN`、`CF_ZONE_ID` 和 `RECORD_TYPE`。只通过环境变量提供的 Token 会从运行环境读取，设置页面不会回显 Token。Windows 本地保存的凭据使用当前用户的 DPAPI，Docker 和安卓保存在仅数据目录所有者可读的文件中。

### Docker 测速参数

| 参数 | 用途 |
| --- | --- |
| `DOWNLOAD_COUNT` | DNS 优选时参与下载测试的数量，默认 10，至少覆盖目标记录数。普通 CDN 测速用页面中的“下载数量”。 |
| `DOWNLOAD_SECONDS`、`CFST_URL` | 每个 IP 的下载测试时长与下载地址，默认 5 秒，默认地址使用 `speed.cloudflare.com`。 |
| `CANDIDATE_FILE` | 可指定容器内的候选文件路径，并在 Compose 添加对应的只读文件挂载。最多 512 项，每行一个 Cloudflare IP 或 CIDR。IPv6 网段支持 /112 至 /128。 |
| `CANDIDATE_COUNT` | 使用内置 IPv6 网段时的抽样数量，默认 128。 |
| `MAX_LATENCY_MS`、`MIN_BANDWIDTH_MBPS` | 首次配置监控时的默认延迟与带宽阈值，之后使用界面保存的设置。 |
