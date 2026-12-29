# HTTP/2 与 HTTP/3

## 协议选择

默认 HTTPS 请求通过 TLS ALPN 在 HTTP/1.1 和 HTTP/2 之间协商。可显式选择：

```go
client.Transport.EnableForceHTTP1()
client.Transport.EnableForceHTTP2()
client.Transport.DisableForceHttpVersion()
```

H2C 是无 TLS 的 HTTP/2：

```go
client.Transport.EnableH2C()
```

只对明确支持 h2c 的明文 HTTP 目标启用。即使主机和端口相同，明文和 TLS 的 HTTP/2 连接也分开复用。强制 HTTP/1 时不会走 h2c。

普通 HTTPS 先选择直连或代理。直连和各条代理路由分别复用连接。使用内建 TLS 的 HTTPS 代理首跳以 HTTP/1.1 发送 CONNECT，隧道内再与目标协商协议。强制 HTTP/2 时目标不接受 h2 会返回错误。h2c 和强制 HTTP/3 有独立的直连路径，不适用上述 CONNECT 流程。

## HTTP/2 调优与指纹

```go
client.Transport.SetHTTP2SettingsFrame(
	http2.Setting{ID: http2.SettingHeaderTableSize, Val: 65536},
	http2.Setting{ID: http2.SettingInitialWindowSize, Val: 6291456},
).
	SetHTTP2ConnectionFlow(15663105).
	SetHTTP2InitialStreamID(3)
```

其他入口：

- `SetHTTP2HeaderPriority`
- `SetHTTP2PriorityFrames`
- `SetHTTP2MaxHeaderListSize`
- `SetHTTP2StrictMaxConcurrentStreams`
- `SetHTTP2ReadIdleTimeout`
- `SetHTTP2PingTimeout`
- `SetHTTP2WriteByteTimeout`
- `SetCommonHeaderOrder`
- `SetCommonPseudoHeaderOder`

这些参数既会影响协议行为，也可能成为指纹的一部分。普通 API client 不应盲目复制某个浏览器的单个数值；优先使用版本与协议边界明确的浏览器 profile，或保持默认值。

## 启用 HTTP/3

```go
client := req.C()
client.Transport.EnableHTTP3()
client.Transport.EnableHTTP3FallbackOnError().SetHTTP3AltSvcFailureCooldown(30 * time.Second)
```

`EnableHTTP3` 建立 HTTP/3 能力和 Alt-Svc 状态；服务端可通过 Alt-Svc 引导后续请求使用 H3。`EnableForceHTTP3` 会对 HTTPS 强制尝试 H3：

```go
client.Transport.EnableHTTP3FallbackOnError().EnableForceHTTP3()
```

建议先开启 fallback 再强制，除非业务明确要求 H3 失败直接返回错误。`CloseIdleConnections` 也会清理闲置的 HTTP/3 连接。`DisableHTTP3` 解除强制 HTTP/3，已在使用的连接等待活动流完成后关闭。

## 回退和可重放 body

`EnableHTTP3FallbackOnError` 允许强制或 Alt-Svc 选择的 H3 在失败后回退 H2/H1，但前提是请求尚未变成不可重放状态。流式 reader、已经部分发送的 body 或有副作用的业务语义，都可能使透明回退不安全或不可行。

`SetHTTP3AltSvcFailureCooldown` 控制失败端点暂时跳过多久：0 使用默认值，负值禁用 cooldown。

## HTTP/3 SETTINGS、Datagram 与 Extended CONNECT

```go
client.Transport.SetHTTP3AdditionalSetting(
	req.HTTP3SettingQpackMaxTableCapacity,
	65536,
).
	SetHTTP3MaxResponseHeaderBytes(256 << 10).
	SetHTTP3Grease()
```

公开 setting 常量包括 QPACK table、blocked streams、max field section、CONNECT protocol、H3 Datagram 和 WebTransport。未知 setting 可通过数值 ID 添加，但需确认对端和协议约束。

新建连接前会检查设置。ID 和取值必须能用 QUIC 变长整数编码，范围为 0 到 2⁶²−1。字段上限由 `SetHTTP3MaxResponseHeaderBytes` 管理，额外设置中不能重复指定 ID 6。ID 8 和 51 只接受 0 或 1，相应的专用开关启用后不能再通过额外设置写入同一 ID。设置方法只保存配置，错误会在建连时返回。

Datagram 与 Extended CONNECT：

```go
client.Transport.EnableHTTP3Datagrams().EnableHTTP3ExtendedConnect()
```

启用 Datagram 会同步 QUIC 层配置。只有上层协议真正需要时才开启。

## QUIC 与 HTTP/3 TLS

平衡性能 profile：

```go
client.Transport.SetHTTP3QUICPerformanceProfile()
```

自定义：

```go
client.Transport.SetHTTP3QUICConfig(&quic.Config{
	HandshakeIdleTimeout: 5 * time.Second,
	MaxIdleTimeout:       45 * time.Second,
	KeepAlivePeriod:      15 * time.Second,
})
```

传入 config 会被 clone。HTTP/3 专用 TLS 使用 `SetHTTP3TLSClientConfig`，不会把 uTLS ClientHello 直接带入 QUIC；具体边界见 [浏览器与 TLS 指纹](10-browser-tls-fingerprint.md)。

## 排障顺序

1. 先用默认 H1/H2 验证业务接口。
2. 开启 `EnableHTTP3` 与 fallback，观察 Alt-Svc 路径。
3. 再尝试 `EnableForceHTTP3` 区分服务端 H3 可达性问题。
4. 检查 UDP、防火墙、代理、DNS、证书和 QUIC idle timeout。
5. H3 可提供核心 `TraceInfo`，但 DNS 与历史 TCP 字段可能为零或不代表 TCP；结合 debug/dump 并与 H2 结果对照。

可编译配置示例：[browser_http3_test.go](examples/browser_http3_test.go)。
