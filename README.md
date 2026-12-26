# game-tunnel

IPv4 over IPv6 by TCP Socket

`game-tunnel` 把本机 IPv4 游戏端口通过 IPv6 TCP 隧道送到服务端，再由服务端按配置转发到目标 `IP:port`。适用于“IPv6 可用、但运营商大量丢弃 UDP 回包”的网络环境。

```text
游戏客户端
  -> 127.0.0.1:<监听端口>（客户端本地 IPv4）
  -> IPv6 TCP 隧道
  -> 服务端
  -> 配置的目标 <IP>:<端口>
  -> 游戏服务
```

UDP 按原始报文边界封装进 TCP；每个本地 UDP 来源会话单独对应一条 TCP 隧道连接。TCP 端口则按原始字节流转发。UDP 会话连续 5 分钟没有收发时回收。

服务端只监听 IPv6 TCP 的隧道端口，并可按配置提供一个内网 Web 状态页。客户端支持 Windows 和 macOS，均提供控制台界面。

## 功能

- 配置下发的转发列表；普通转发监听 `127.0.0.1`，Minecraft override 的 UDP 监听本机非回环 IPv4。
- UDP/TCP 白名单转发。
- 服务端可按端口映射到指定的目标 `IP:port`，未配置时回退到 `127.0.0.1:<同端口>`。
- Minecraft Bedrock NetherNet：可选把 SDP answer 的 UDP 候选地址改写为客户端本机 IPv4，使 WebRTC 数据走现有 TCP 隧道。
- 客户端/服务端整体版本握手：两端的启动日志、状态 API 和配置响应都显示版本号。
- 按 `minClientVersion` 过滤配置：服务端只向客户端下发其版本支持的转发项。
- Web 状态页可以广播一段字符串，所有在线新版客户端会在下一次心跳时打印到控制台。
- 客户端持久心跳连接，按 `p` 显示/隐藏最近 10 次心跳的平均 RTT。
- 服务端 Web 状态页：按客户端汇总延迟，按客户端分组展示当前活动连接。
- 旧版客户端兼容；没有心跳的旧客户端不显示延迟。

## 目录

```text
cmd/game-tunnel-server        服务端入口
cmd/game-tunnel-client        客户端入口（Windows / macOS / Linux 源码）
internal/protocol             请求、响应、UDP 帧、心跳上报
internal/buildinfo            客户端/服务端共用的整体版本号
internal/config               配置结构与校验
internal/server               IPv6 监听、转发、心跳、Web 状态页
internal/client               IPv6 检测、配置获取、本地监听、隧道
internal/logging              可执行文件同级日志
deploy/                       systemd 单元和配置示例
local.mk.example              本地默认地址注入示例
Makefile                      跨平台构建
```

## 构建与默认地址注入

客户端没有硬编码的默认服务器地址。源码中的 `main.defaultServerAddress` 是字符串变量，公开源码构建时为空；不带地址启动客户端时会要求用户输入服务端地址。

本地开发可以通过**不纳入 git 的 `local.mk`** 在编译期注入默认地址：

```bash
cp local.mk.example local.mk
# 编辑 local.mk：
# DEFAULT_SERVER_ADDRESS ?= tunnel.example.com:40000
make release
```

`Makefile` 会读取 `local.mk`，并通过链接参数把地址写入客户端：

```text
-ldflags "-X 'main.defaultServerAddress=tunnel.example.com:40000'"
```

`local.mk` 已加入 `.gitignore`，不要提交。也可以在命令行临时覆盖：

```bash
make DEFAULT_SERVER_ADDRESS=tunnel.example.com:40000 release
```

没有 `local.mk` 或 `DEFAULT_SERVER_ADDRESS` 为空时，构建不会注入地址。直接用 `go build` 也不会自动读取 `local.mk`，需要使用 `make` 或自行传 `-ldflags`。

常用构建目标：

```bash
make test
make vet
make release
make client-macos-universal     # 需在 macOS 上运行，使用 lipo + codesign
```

`make release` 生成服务端、Windows 客户端、Linux 测试客户端和两个 macOS 架构客户端。产物在 `dist/`（已忽略）：

```text
game-tunnel-server
game-tunnel-client.exe
game-tunnel-client-linux-amd64
game-tunnel-client-macos-arm64
game-tunnel-client-macos-amd64
game-tunnel-client-macos-universal   # 在 macOS 上由 client-macos-universal 生成
```

**服务端没有内置的默认公网地址**：`serverPort` 必须由配置文件提供，`webListen` 可选，TCP/UDP 目标在未配置时默认 `127.0.0.1:<同端口>`。服务端入口只有 `-config` 标志（默认 `config.json`）和日志文件名；不会访问客户端默认地址变量。

## 服务端配置

示例见 `deploy/config.example.json`，其中地址和密码均为占位值：

```json
{
  "serverPort": 40000,
  "webListen": "127.0.0.1:8090",
  "showPassword": true,
  "udpTargets": {
    "9000": "192.0.2.50:9000",
    "9001": "192.0.2.50:9001"
  },
  "forwards": [
    {
      "name": "Example UDP 1",
      "tcpPorts": [],
      "udpPorts": [9000],
      "minClientVersion": "0.1.0",
      "password": "change-me"
    },
    {
      "name": "Example UDP 2",
      "tcpPorts": [],
      "udpPorts": [9001],
      "minClientVersion": "0.1.0",
      "password": "change-me"
    }
  ]
}
```

字段说明：

- `serverPort`：服务端监听的 IPv6 TCP 端口，必填。
- `webListen`：可选，Web 状态页监听地址，格式 `host:port`；留空则不启动 Web 服务。
- `showPassword`：`true` 时客户端收到的列表包含真实 `password`；`false` 时改写为 `有`/`无`（有密码为 `有`，无密码为 `无`）。
- `forwards`：每个服务有名称、TCP 端口列表、UDP 端口列表、可选游戏密码和可选的 `overrideType`。同一份配置可以放多个使用相同 `overrideType` 的 forward，只要端口不冲突。
- `minClientVersion`：每个 forward 支持的最低客户端版本（`major.minor.patch`）；留空按 `0.1.0`。客户端请求配置时携带版本，服务端只返回 `minClientVersion <= 客户端版本` 的 forward；Minecraft forward 应设为 `0.4.0`。
- `tcpTargets` / `udpTargets`：可选的服务器内部映射，键是 `forwards` 中已声明的监听端口，值是目标 `IP:port`（必须是 IP 字面量）。没有映射的端口默认转发到 `127.0.0.1:<同端口>`。这些映射和 `webListen` 不会出现在下发给客户端的 JSON 中。
- 所有端口要求 `1..65535`。同一协议下同一端口不能出现在多个服务里；同一端口可以同时出现在 TCP 和 UDP 列表里。
- `overrideType`：可选的协议感知转发类型；留空是原始 TCP/UDP 直转，目前支持的值为 `"minecraft"`（Minecraft Bedrock 26.60+ NetherNet）。这类 forward 必须恰好有一个 TCP 信令端口、至少一个 UDP 端口，并且 `udpPorts` 要包含这个 TCP 信令端口。例如：

  ```json
  {
    "name": "Minecraft Bedrock",
    "tcpPorts": [19132],
    "udpPorts": [19132, 19133, 19134],
    "overrideType": "minecraft",
    "minClientVersion": "0.4.0"
  }
  ```

  服务端只改写成功 SDP answer 中 UDP `a=candidate` 行的地址，指向客户端本机 IPv4，并保留每条候选原本的端口；只改写 `udpPorts` 中声明的端口。`a=identity` 和 `a=fingerprint` 不变，不终止 DTLS。客户端会把该 forward 的 UDP 端口绑定到本机非回环 IPv4，而 TCP 信令仍在 `127.0.0.1`。可用环境变量 `GAME_TUNNEL_LOCAL_IPV4` 指定本机 IPv4；默认自动选择默认路由的 IPv4。未知 `overrideType` 会被拒绝。
- 服务端只转发列表内的端口；对未配置端口的转发请求会拒绝。

**密码只是游戏服务器密码的展示信息，客户端不会用它做隧道鉴权，服务端也不校验它。** `showPassword=true` 时，任何能连接服务端的客户端都会拿到这个密码。不要把其他系统的密码填进这里。

## 服务端部署

一个典型的 systemd 部署目录：

```text
/opt/game-tunnel/
  game-tunnel-server
  config.json
  README.md
  game-tunnel-server.log
```

`deploy/game-tunnel.service` 示例使用 `/opt/game-tunnel` 和 `game-tunnel` 用户，可通过 `systemctl enable --now game-tunnel` 启用。修改 `config.json` 后需要重启服务：

```bash
sudo systemctl status game-tunnel
sudo systemctl restart game-tunnel
sudo journalctl -u game-tunnel -f
```

服务端监听 IPv6 TCP `[::]:<serverPort>`。如果配置了 `webListen`，同时启动内网状态页；示例中为 `http://127.0.0.1:8090/`。状态页每 2 秒自动刷新：

- 运行时间和活动连接统计。
- 转发映射（监听端口 → 目标 `IP:port`）。
- 按客户端地址汇总的平均延迟（最近 10 次心跳）、最近延迟、心跳次数和最近心跳时间。
- “当前活动连接”按客户端分组，列出心跳/UDP/TCP、端口、目标、开始时间、持续时间和心跳详情。
- 页面上的“广播消息”表单会调用 `POST /api/broadcast`（JSON：`{"message":"..."}`）；消息最长 512 字节，所有当时在线且运行新版客户端的连接会在下一次心跳时在控制台打印一次。广播不持久化，也不发给之后才连上的客户端。

JSON 接口为 `GET /api/status`，包含 `clients` 数组和 `connections` 数组。页面不显示游戏密码，**没有登录鉴权**；只应在受信任内网或本机访问，不要把 `webListen` 暴露到公网。

手工运行：

```bash
./game-tunnel-server -config ./config.json
```

## Windows 客户端

文件：`game-tunnel-client.exe`。

1. 解压到普通可写目录。客户端需要可用的 IPv6。
2. 双击运行；或从命令行启动。支持直接传入服务端地址：

   ```text
   game-tunnel-client.exe
   game-tunnel-client.exe host:port
   ```

3. 若构建时通过 `local.mk` 注入了默认地址，直接回车使用默认值；否则必须输入地址。
4. 取得列表后在 `127.0.0.1` 监听配置的 TCP 端口。普通 UDP 端口也只在 `127.0.0.1`；标了 `overrideType: "minecraft"` 的 UDP 端口改在本机非回环 IPv4 上监听，并在控制台打印地址。
5. 游戏连接 `127.0.0.1` 上对应端口。按 `p` 显示/隐藏最近 10 次心跳的平均 RTT，按 `Ctrl+C` 退出。

行为细节：

- 普通转发只绑定 IPv4 回环地址 `127.0.0.1`；NetherNet 的 UDP 监听例外，会绑定本机的非回环 IPv4（可用 `GAME_TUNNEL_LOCAL_IPV4=192.0.2.10` 覆盖）。这个 UDP 端口因此对同一局域网可见，请用系统防火墙限制。
- 日志写在可执行文件同目录的 `game-tunnel-client.log`；目录不可写时会提示，但客户端仍会运行。
- 某个本地端口被占用时会跳过该端口；如果没有任何端口监听成功，客户端退出。
- 双击且出错时会停在“按回车键退出...”，带参数运行时不等待。
- 连接服务端强制使用 IPv6；域名只按 AAAA 解析，IPv4 字面量不能使用。
- `p` 单键需要控制台/Terminal；如果输入被重定向，会回退为输入 `p` 后回车。

## macOS 客户端

文件：

```text
game-tunnel-client-macos-universal   Apple Silicon + Intel 通用二进制
game-tunnel-client-macos-arm64       Apple Silicon
game-tunnel-client-macos-amd64       Intel
```

使用方法：

1. 解压到普通可写目录；如果压缩包没有保留执行权限，执行 `chmod +x game-tunnel-client-macos-universal`。
2. 打开 Terminal：

   ```bash
   ./game-tunnel-client-macos-universal
   ./game-tunnel-client-macos-universal '[IPv6 地址]:40000'
   ```

3. 与 Windows 一样，未注入默认地址时需要输入地址。
4. macOS Terminal 通过 termios 支持单键 `p`，同时保留 `Ctrl+C`；非交互输入会回退到 `p` 后回车。
5. 二进制带 ad-hoc 签名但没有 Apple 公证。从浏览器下载触发 Gatekeeper 时，在“系统设置 → 隐私与安全性”中允许，或：

   ```bash
   xattr -d com.apple.quarantine ./game-tunnel-client-macos-universal
   ```

`make client-macos-universal` 只在 macOS 上运行（需要 `lipo` 和 `codesign`）。

## 心跳与兼容性

客户端始终维持一条独立的心跳 TCP 连接，每秒发送一次心跳。新版客户端使用 `KindHeartbeat` 请求，并把上一轮的最近 RTT 和最近 10 次平均 RTT 上报给服务端；服务端 Web 页面据此显示延迟。心跳断开会自动重连，重连时清空旧样本。

较早的、不带 RTT/心跳的客户端仍然兼容：协议版本仍为 1，普通 UDP/TCP 转发没有改变。旧客户端没有心跳时，Web 只能把它作为有活动游戏连接的客户端列出，延迟为空。Minecraft override 转发会下发 `overrideType:"minecraft"`；新版客户端使用协议 Kind 6 并在握手后携带本地 IPv4，服务端据此重写 SDP。旧客户端不认识 `overrideType`，仍按普通 TCP/UDP 转发处理，不会被破坏，但远程 Minecraft UDP 不会被打通。

## 版本与握手

客户端和服务端共用 `internal/buildinfo.Version`（当前 **0.4.0**），两端启动日志会打印它。服务端 `/api/status` 的 `serverVersion` 和配置响应的 `serverVersion` 供客户端显示；状态页同时显示每个客户端的 `clientVersion`。

客户端启动时先用协议 Kind 7（`KindHello`）发送自己的版本，服务端记录并在日志打印 `client hello ... version`，响应中返回服务端版本。随后客户端请求配置时用 Kind 8（`KindConfigClientVersion`）再次携带客户端版本；服务端只返回兼容该版本的 forward，并在响应中给出 `serverVersion`。历史客户端使用不带版本载荷的旧 `KindConfig` 时，服务端按默认 `0.1.0` 处理，因此会收到 Palworld/Don't Starve 等最低版本为 `0.1.0` 的服务，但不会收到最低版本为 `0.4.0` 的 Minecraft。原协议头 `version=1` 以及普通心跳/转发请求保持兼容。

## 广播

状态页的“广播消息”表单调用 `POST /api/broadcast`：

```json
{"message":"现在进行服务器维护，请 5 分钟后重新连接"}
```

成功返回 `{"ok":true,"id":1}`。消息会去掉首尾空白，要求 1–512 字节且不含控制字符（换行、回车和制表符除外）。服务端把消息放进内存广播队列；每条在线的心跳连接在下一次心跳响应中取走一条并打印到控制台（同时写客户端日志），同一条消息对同一连接只打印一次。广播不持久化，重连或后来才连接的客户端不会收到旧消息；旧客户端会忽略心跳响应中的 payload。当前客户端版本 0.4.0 已支持。

## 日志与安全

- 服务端日志默认写在可执行文件同目录的 `game-tunnel-server.log`，并输出到 systemd journal。
- 客户端日志写在可执行文件同目录的 `game-tunnel-client.log`。
- 日志记录启动、配置摘要、连接建立/失败和退出，不记录游戏密码。
- 隧道不加密；`showPassword=true` 时游戏密码以明文发送。
- 服务端和 Web 状态页都没有用户鉴权；服务端只做端口白名单。
- 只提供 IPv6 传输；UDP-over-TCP 在高丢包/抖动线路上可能出现队头阻塞。
- 未签名的 macOS 构建需要用户确认 Gatekeeper；正式分发建议使用自己的签名和公证。

## License

This project is licensed under the GNU General Public License v3.0. See [LICENSE](LICENSE).
