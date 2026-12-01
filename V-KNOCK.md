# V-Knock device client

V-Knock is the VOS device-side integration for
[Knock](https://github.com/huluxiaohuowa/knock). This first development version
adds a `knock` command to the upstream 0.67.0 client. Running the regular
`frpc -c frpc.toml` command uses the original relay behavior.

Set `KNOCK_API_URL` to the HTTPS address of the Knock service. For local
integration tests, loopback HTTP is also accepted. Set
`KNOCK_DEVICE_TOKEN` through the deployment's secret mechanism. The token
authorizes the device-side API and is independent of the original relay token.
The CLI verifies HTTPS normally and refuses redirects.

```sh
frpc knock start
frpc knock list
frpc knock approve SESSION_ID
frpc knock deny SESSION_ID
frpc knock end SESSION_ID
```

`start` creates a 30-minute pending request. An authorized developer requests
access through the Knock API. The device can then approve or deny the request,
or end an active session. Each successful command prints the API JSON response.
See the [server API reference](https://github.com/huluxiaohuowa/knock/blob/main/KNOCK.md)
for roles, status values and errors. The device CLI handles the consent workflow.
The VOS app page, packaging, and session-specific tunnel are future work.

## 简体中文

V-Knock 是 VOS 设备侧协助组件。当前开发版在上游客户端中加入
`frpc knock` 子命令。原有客户端配置和启动命令继续适用。

通过 HTTPS 配置 `KNOCK_API_URL`，由部署环境注入
`KNOCK_DEVICE_TOKEN`。设备侧用 `start` 发起会话，使用 `list` 查看
状态。开发者申请后用 `approve` 或 `deny` 处理，也可以用 `end`
结束。默认有效期为 30 分钟。HTTP 路由、状态和错误码见上面的服务端
API 文档。
