# xui-remote

用 Telegram 管理 3x-ui：改路由、查出站、拿订阅链接，手机上就能操作。

路由改动先暂存，确认后统一提交并重启 Xray。提交前保存快照，提交后取样检查路由是否走向预期出站，有问题可以回滚。

<img src="docs/screenshots/status-and-menu.png" width="360" alt="Telegram 中的运行状态与功能菜单">

## 能做什么

- **路由**：增删规则、调整顺序、修改匹配条件和目标出站，测试域名或 IP 的实际路由。
- **出站**：查看和删除出站、管理出站订阅、检查连通性，临时指定负载均衡器使用的出站。
- **客户端**：新增客户端并选择入站、流量额度和有效期，续期、修改额度、启停、清零流量、删除（可撤销），查看流量、订阅链接和二维码。
- **日常管理**：查看运行状态和错误输出、重启 Xray、启停入站。

## 开始使用

需要一个支持管理员 API Token 的 3x-ui 面板，以及一个独立的 Telegram Bot。运行机器须能访问面板和 Telegram。

从 [Releases](https://github.com/sleepingF0x/xui-remote/releases) 下载对应架构的压缩包（`amd64` 或 `arm64`）：

```bash
curl -fsSL https://github.com/sleepingF0x/xui-remote/releases/latest/download/xui-remote_linux_amd64.tar.gz | tar -xz
cd xui-remote_linux_amd64
cp config.example.yaml config.yaml
```

压缩包里有程序、配置示例和 systemd 服务文件，`checksums.txt` 可用来校验下载。也可以安装 Go 1.27 或更高版本后从源码构建：

```bash
git clone https://github.com/sleepingF0x/xui-remote.git
cd xui-remote
go build -o xui-remote .
cp config.example.yaml config.yaml
```

编辑 `config.yaml`，填好这四项：

| 字段 | 填什么 |
| --- | --- |
| `panel.base_url` | 面板地址 + `webBasePath` + `panel/api/`，见下方示例 |
| `panel.api_token` | 面板中创建的管理员 API Token |
| `telegram.token` | 向 Telegram 的 @BotFather 创建 Bot 后取得的 Token |
| `telegram.allowed_chat_ids` | 允许操作的用户 ID，替换示例中的 `0`；个人 ID 可向 @userinfobot 查询。要在群里使用，再加上群 ID，群里只有同样列出的成员才能操作 |

比如面板地址是 `http://127.0.0.1:2053`，`webBasePath` 是 `/panel/`，则 API 地址为 `http://127.0.0.1:2053/panel/panel/api/`。两个 `panel` 都要保留。其他配置见 [config.example.yaml](config.example.yaml)。

检查连接并启动：

```bash
./xui-remote -config config.yaml -check
./xui-remote -config config.yaml
```

在 Telegram 中向 Bot 发送 `/start`，通过下方键盘或「← 主菜单」里的按钮操作。平时也可以直接发送内容，Bot 会列出能做的事：

- 发送域名、IP 或网址，可以测试流量走哪个出站，也可以加入路由规则。网段可以加入规则，测试时请发一个具体 IP。
- 发送客户端邮箱可以查看详情。订阅链接、单条链接和二维码都能返回原客户端，分享消息会留在聊天中。
- 发送订阅链接可以添加出站订阅。解析失败可直接重试，已经添加但首次拉取失败时，点「重试刷新」只会刷新已有订阅。

按钮操作出错时，Bot 会弹窗说明原因，或在进度消息里显示结果。如果客户端修改已成功、详情暂时无法读取，点「刷新」即可查看最新状态，无需重做刚才的操作。

长期运行可参考 [systemd 服务文件](xui-remote.service)，按其中的路径放置程序和配置，并创建对应的服务用户。习惯用 Docker 的用户可使用仓库中的 [Compose 配置](docker-compose.yml)，镜像为 `ghcr.io/sleepingf0x/xui-remote`。`./xui-remote -version` 显示当前版本。

## 改动何时生效

路由和模板出站的修改会先暂存。点「查看改动」或打开「⚙️ 配置」，核对后点「提交…」。确认提交会写入全部暂存改动并重启运行中的 Xray，**现有连接会断开**。丢弃会清空全部暂存改动。

提交后会确认 Xray 仍在运行。新配置导致 Xray 无法启动或被面板拒绝时，会自动把面板恢复为提交前的配置，改动留在暂存区，修正后可再次提交。

提交成功后默认有 5 分钟确认期。请在截止时间前点「✅ 保留改动」。到期未确认且面板配置未再变更时，Bot 会尝试自动恢复原配置。确认期在 Bot 重启后依然有效，可用 `apply.confirm_minutes` 调整，设为 `0` 关闭。Xray 已停止时只保存配置，不验证，也不进入确认期。

更换域名时，在「管理域名」里先添加新域名，再点「继续编辑」按编号移除旧域名，最后一起提交。「管理 IP」可添加 IP、网段或分类。每行输入一项，格式有误时整批重发。同一条规则同时含域名和 IP 时，仅开放域名编辑。

直接添加 `www.example.com` 会保存为 `domain:example.com`，含所有子域名。仅匹配该主机请发送 `full:www.example.com`。路由测试保留完整主机名和显式端口，例如 `/test https://www.example.com:8443/path` 测的是 `www.example.com` 的 TCP 8443 端口，未指定时使用 TCP 443。

新增路由时，可以把匹配值并入同一出站、同一匹配类型且没有附加条件的已启用规则。基础设施规则不参与快捷并入。暂存前会检查正则语法及 `ext:文件名:分类名` 格式，实际文件和分类仍需面板支持。

自动验证对每条改动的规则最多抽取 3 个匹配值，优先检查本次新增的值。正则、关键词等无法取样的会标明跳过。路由测试只反映当前运行配置，未提交的改动不参与测试。

提交时还会检查有没有误伤：提交前，在旧配置上对改动位置以下、没有改动的规则各取一个样本（最多 20 条）；提交后用同样的目标再测一遍，列出流量去向变了的规则。新加的规则位置太靠前或范围太宽、接走了别的规则的流量时，这里就能看出来。

客户端的改动会立即写入面板，不经过暂存区。流量和天数可以填整数，也可以分别写成 `50 GB` 和 `30 天`。续期从原到期日算起，已过期的客户端从今天算起。「从今天重设」覆盖原到期日，可能缩短有效期。被面板停用的客户端（比如流量用尽），续期或提高额度后不会自动启用，需要手动点「启用」。删除前会在状态目录保存这个客户端的凭据，点「撤销删除」可以用原来的 UUID 和订阅 ID 重建，已发出去的链接继续可用，但已用流量会清零。

入站启停会立即执行；出站订阅直接写入面板，需要另行重启 Xray 才生效；负载均衡器的临时指定在重启后失效。这些操作不进入暂存区。快照回滚会整份恢复 Xray 配置模板，不包含入站、客户端和出站订阅。

配置中含有面板管理员凭据，请妥善保管，只允许可信的聊天 ID 操作。不要与面板自带的 Telegram Bot 共用 Token。

遇到面板接口兼容问题，可以运行只读自检：

```bash
./xui-remote -config config.yaml -selftest
```

[MIT License](LICENSE)
