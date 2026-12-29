# 历史缺陷与属性测试

`0d788a9` 上的 4 组失败诊断已变为普通回归属性。每组用边界值、参数组合、独立参考算法或受控调度检验一个可以复述的行为。合并、移植、同一修复的后续调整可以共享一组属性。一个提交也可能涉及多项行为。

## 复测

```sh
go test -mod=readonly -timeout=4m -count=1 ./... ./internal/testdata
go test -mod=readonly -timeout=4m -race -count=5 -shuffle=123 -run '^TestHistorical' ./... ./internal/testdata
(cd examples/find-popular-repo && go test ./...)
(cd examples/opentelemetry-jaeger-tracing && go test ./...)
(cd examples/upload/uploadclient && go test ./...)
(cd examples/upload/uploadserver && go test ./...)
(cd examples/uploadcallback/uploadclient && go test ./...)
(cd examples/uploadcallback/uploadserver && go test ./...)
```

下表的 84 行关联 216 个不同提交和 60 个以 `TestHistorical` 开头的测试。59 个在本机运行，WASMFetch 需在提供 Fetch 的 js/wasm 环境运行。枚举模型、反例及 Z3 复核步骤见[不变量](19-invariants.md)。竞态检测只覆盖实际执行的交错。

## 原基线的四项失败诊断

在 `0d788a9` 运行带 `req_known_failures` 标签的诊断，两轮都出现这四项失败。现有测试移除了构建标签，断言期望行为，见[重试、解码和上传](../known_property_test.go)及[分片下载](../parallel_download_test.go)。

| 来源 | 后缀 | 现行判据 |
| --- | --- | --- |
| 47d3033 → 9454280 #353 | RetryCookies | 1–3 次重试，每轮只追加一份公共 Cookie 和一份公共表单值，保留请求级值 |
| 4c03790 #535 | DecodeSplit | GBK 的“中”在 D6 后或完整 D6 D0 后切开，附三种尾串，结果与整段解码相同 |
| e39eaa0 #160 → 45ea514 | KnownMultipartLength | 1、512、513 字节文件，RoundTripper 接收的 ContentLength 等于实际 multipart 字节数 |
| 694e092 | ParallelCompletion | 分片多于工作者时仍结束，逐段内容合并为唯一原文，不因通知阻塞而挂起 |

## 默认属性

下表各后缀均加前缀 `TestHistorical`。按文件定位到 [请求](../request_property_test.go)、[响应](../response_property_test.go)、[重试](../retry_property_test.go)、[客户端](../client_property_test.go)、[H2](../internal/http2/transport_property_test.go)、[H3 和 Qlog](../internal/http3/qlog_property_test.go)。输入为确定性生成的边界、组合或调度。

| 来源 | 后缀 | 触发域和判据 |
| --- | --- | --- |
| 48e2904 #90 | URL | 空查询表、重复键、转义值重复 0–5 次，解析后逐值与 url.Values 相同 |
| f5f67ba 97dba0e 48b5f1b | URL / PathTemplates | 单键切片的 196 组前缀与区间按原序拼接。查询与表单忽略空列表，解析失败不采用部分结果。通过设置方法传入共享切片不串值。公共原样和转义路径参数按优先级替换 |
| 9a27463 | URL | http/https 补 scheme 后仍有原主机，查询值不丢失 |
| 1aaca39 | URL | 基础路径带 0–5 个尾斜杠，空路径原样保留，其余按单斜杠拼接 |
| 1aaca39 | Headers | 公共切片长 1–8 且预留容量，两个请求追加与修改互不污染。HTTP/1 追踪和自定义顺序四种组合，写请求时不改输入且保留首个写错 |
| 2dd79a9 dbb8317 #153 | Payload | GET 开关 × HEAD/OPTIONS/POST × 空串及特殊字符，正文和重放函数同时保留或移除 |
| 4c18d7e | Payload | 空值、空格、加号、非 ASCII 表单，类型和正文符合 url.QueryEscape |
| 7e8e5f4 #333 | Payload | 强制 multipart 再关闭，表单恢复普通编码 |
| df2d3d4 ad9fd1e #265 | Payload | 同一结构体按公共 JSON/XML 类型编码，标准库反解等于输入 |
| c2cb321 | Payload | 五种内存字节串与默认、指定类型交叉，发送前可完整读两次。传输层收到原字节串及实际长度，类型为显式值或标准库探测结果 |
| ae5462a c241dd0 | Multipart | 无其他字段也能读到完整文件，含零长度和 511/512/513 字节 |
| 34313bd 362f34c | Multipart | 文件与文本共存，标准库依序读到文本、文件、EOF |
| e0a8d38 10c1189 | Multipart | 磁盘路径、字节及 reader 的字段名和文件基名不变。引号、反斜线、非 ASCII 及重复参数保持转义和顺序 |
| 767a6b9 5323efe #300 | Multipart | 文件与字节源重放 3 次，每次内容逐字节相同 |
| ba3ab25 e3a4bfb | Multipart | 回调间隔 1 小时，非空文件结束恰好报告完整长度 |
| 45ea514 88a888d d34ebe5 #433 | Multipart | 0–32769 字节不缓存在 Request.Body，已知长度与实际编码一致，未知时为 -1 |
| 694e092 | MultipartErrors | 0–4 对前置字段，打开文件失败经管道传回原错，奇数项拒绝 |
| 45ea514 | MultipartErrors | 1–4 次重试拒绝一次性 reader，另校验缺失字段组合的错误 |
| c710b52 2a9647f | Response | 0、1、511–513、8193 字节和 5 类长度提示，缓存不预读，重复读取只关闭一次。转换结果为 nil 也缓存。缺少关联客户端时仍能读取和解码 |
| 333d103 | Response | 相同长度域下末尾读错，返回值和缓存都保留已读前缀 |
| 6e38959 #152 | Result | 自动读取后，200–599 的底层正文仍可完整读取 |
| 0f702b4 | Result | 101/199 信息响应不自动读取或关闭 |
| f6d8ca3 2ab7eb5 f51cc13 | Result | 关闭自动读时仍解码结果，XML、JSON、空及未知类型选择正确。正文转换器改变类型时根据转换后的头选择解码器 |
| 637f9c0 47a82c9 029862c | Result | 未知类型回退到 JSON，仅启用调试的自动解码记录调试日志。三种类型与 200、400、500 交叉，解码失败不交付成功或错误结果 |
| 36341da 795e668 a50ca79 | Result | 值、指针、空指针、二级指针和 nil，成功或错误目标正确，Into 回填二级指针。Into(nil) 返回错误，公共错误目标按请求分配 |
| 890b503 c64918d | Result | 400/404/500/599 的 Into 返回状态错误且不改目标，2xx/3xx 可解码 |
| 2cd0d98 dfcc12c #406 | Limits | 上限 1、2、511–513、4096 的 ±1，HEAD 不按提示误拒，已知超限不读，未知超限只交付上限 |
| 02374e7 972c11d 5981b1f | Download | 缓存和流式两种下载各 5 个负载，嵌套文件完整且下载结束可删除。另检查缺失目标、写入与关闭错误 |
| 2ffcfc5 67b393b #210 | Retry | 预算 0–4，失败 0–5 次，尝试数为 1+min(预算,失败数) |
| 468f407 5ed1935 7cd661a | Retry | 请求前失败与 503 同一预算，失败耗尽时保留请求和错误 |
| 0e11a19 #98 | Retry | 每轮钩子修改查询参数，下一次发送的编号与实际尝试一致 |
| bc28d01 d84cba7 #243 | Retry | 请求级 Cookie 每轮恰好一份，公共 Cookie 另见 RetryCookies |
| 214b495 9336939 059a0ee 28436eb 9e2d4b1 | Retry / Failure | 重试、传输失败、解码失败时，1–4 个客户端响应中间件都执行 |
| b064bf0 868660c ac9ac4d 45ace4b | Failure | 请求前、取正文、传输、解码、首个后置钩子失败时，Send 与 Response.Err 一致，后续 nil 不覆盖 |
| a8de26d f927183 64b3c41 895cbd0 4994a59 6ff4285 | Failure | 无底层响应时状态未知，头为空，Into 返回原错误 |
| 694e092 | Retry | 禁用自动读时每次重试前关闭上一个正文，最终正文留给调用方。声明 1 字节、实际 65536 字节时，清理至多读取 2048 字节 |
| 5d1cb2b b4352e0 6b77018 | Cancellation | 虚拟时钟延迟 1ns、1ms、1min 取消 1h 退避，立即退出，包装取消也不重试 |
| ca13a83 490ffb5 | Clone | 1–5 层包装，子客户端修改重试、查询、头不改变原客户端。查询和表单保留 nil 及非 nil 空切片 |
| 314aef5 1b84d71 #233 | Clone | 克隆的两层中间件链按逆序各执行一次，命中子客户端的拨号器与响应钩子 |
| 2522eb2 d9fef28 abc4962 | Clone | 请求前修改先于客户端包装，传输包装可见公共头和 Cookie |
| 2ecb93d e9938ff d702aad 08cabbc | Clone | 接口型 Jar 工厂创建、克隆、清理各调用一次，清理不影响父客户端 |
| 19d3d87 | Redirect | 301/302/303/307/308 不跟随时保留首次正文及状态，无额外错误 |
| b144240 db983bb #489 | Redirect | 三类目标域 × 五种跳转，仅跨派生域清除选定字段，其他字段保留 |
| 694e092 | Parallel | 1/2/4/7 工作者，HEAD 长度 -1/0 正确报错，不论分片数是否超过并发数都按序合并。保留末次写错，清理临时文件且不关闭外部输出 |
| 831992b | Trace | DNS 未完成时用结束时间，完成后用 DNS 耗时，三个时间量级 |
| be24aaa #214 | Trace | 未读完时使用请求返回时间，已读完使用接收时间。时刻倒序计零，追踪起点可独立于请求起点 |
| 694e092 | Trace | 4 个并发写入方各更新 DNS 16 次，同步快照时长非负，配合 -race |
| c7e2ddf ebb4e35 9f36cf3 ca23a73 e487483 ca6f36d | Dump | HTTP/1.1 和 HTTP/2 各 4 个标记，公开的 Response.Dump 和客户端输出分别收到对应头和状态，更改选项后保留输出 |
| 694e092 | Dump | 禁用、替换输出或请求失败均关闭自有文件，克隆不关闭原文件 |
| 16f0680 #275 | H2 | HPACK 动态表 4096–131072，解码对端同大小表更新和头字段 |
| 7b2415b #275 | H2 | 连接流量窗口独立于不同的流级窗口，收发值符合初始窗口加各自增量 |
| e8ed815 #181 | H2 | 16 个并发奇数流 ID，仅返回各自活跃请求，中止后不可见 |
| 43a4efb 5754208 #491 | H2 | GOAWAY 等 4 种错误 × 1–9 字节，重放新正文或拒绝不可重放请求。只验证重试判定层 |
| 2abac7b 7c46314 | H3 | 本地 QUIC、四组 SETTINGS，响应关联原请求、TLS h3 和原路径正文 |
| f1c7141 dcdcd1a 8bf45da | H3 | 0/1/15/32 个扩展设置，压缩开关影响请求，字段长度上限反映到 SETTINGS |
| 0d788a9 | Qlog | Datagram/ExtendedConnect 缺失、0、1 交叉 7 种长度，解码三态准确且扩展映射独立 |
| 0d788a9 | Qlog | 1/2/8/32 个并发写入，取消恰好关闭一次，随后写入不转发 |
| 0d788a9 | H3 | 实际 FrameCreated 按 QUIC 变长整数独立计数，帧长度不含单向流类型，载荷长度不含帧头 |

已有随机属性 `TestEncodeQueryParamsMatchesLegacyRandomized` 和 `TestSortKeyValuesMatchesLegacyAcrossHeaderCases` 分别用 seed 1 生成 500 和 200 轮，对照旧实现。另有 `TestCanonicalHeaderKeyEqualMatchesTextproto` 穷举字节。已复测，不重复计入新增项。

## 延伸覆盖

| 来源 | 后缀 | 判据和边界 |
| --- | --- | --- |
| 76f98fd ed97e94 addfc5e 8335591 51e7e9f 548f200 93b933a 59c5ef0 | Charset / CharsetFragments / DecodeReadSizes | 组合媒体类型、声明、大小写、BOM、分片与输出缓冲。编码后的有效字节与目标文本一致，压缩标记存在时不二次转换。另有 `FuzzEncodingPrescan` 对照完整 tokenizer |
| 3553f5e 839873e 92a6bfb a88f9c9 b7d35de | URL / PathTemplates / RetryCookies | 请求键覆盖公共键，其他重复查询值有序保留。普通、原样和转义参数交叉空键、嵌套括号及重复占位符。头排序另有随机对照 |
| 71f7151 7f83158 4dd49b4 13811c9 3da9823 787c86b 5a3fb09 fa8a09f | CloneConcurrent / Trace / DumpClones | 并发克隆后分别更改 Cookie、Header、代理头和 dump。跟踪快照不回写父请求，共享输出操作串行 |
| 1c31a65 b713f87 9d5943a 4215f03 e6d3257 382b9b1 384ff51 21697a2 649861d 7cde489 | WireDownload | 三个协议走本机 TCP/TLS 或 QUIC，响应关联原请求，原始请求和响应附带的请求均保留调用方上下文值。检查 Host、排序、dump 次数、原始字节进度、解压后正文及 trace |
| 2b40602 04e3ece ea655ca | H2RequestFields / H3RequestFields | 主机非法时编码器无输出，字段值非法时报字段名且不回显值。测试方法、长度、顺序、Cookie 和 User-Agent 的组合 |
| da5269b 18c1609 19bac2c 62efe1e d673df0 fe9bec8 db241c2 422b280 | Dial / ProtocolSwitch / CachedProbe | 空代理参数保留原配置。H1、H2、H2C 自定义拨号保留上下文。切换协议后按配置实际发送，缓存未命中不消费一次性正文 |
| c1755f3 0602357 7a7eada 4a167cb | AltSvcDiscovery / AltSvcJar | 本机替代地址、候选轮换、冷却、同键并发读写、过期项移除。缓存值指针由使用者只读 |
| e75d6fd 88db662 c2a3bbf f670f32 a2c0d01 2652b4d 8734f12 30245bf | H2Close / H2AbortClose / H2Response / H2Dial / H2SharedDial / H2AddConn | 慢关闭不占池锁，连接中止后又取消请求也要等请求体关闭。失效连接不入池，成功拨号先发布再唤醒。不同上下文独立取消 |
| 43a4efb 5754208 c99ed5a | H2ReservationLoss / H2StreamIDs | 在 GotConn 回调内使已预留连接失效，未开流的正文仍可重试且最后只关闭一次。奇数编号、最大值、窗口和预留单独核对 |
| 451dc9b f096559 7b6780f | HTTP1Retry / HTTP1Framing | 写入前后是否允许重发。分块编码与长度并存时分块优先。Pragma 仅在缺少 Cache-Control 时补 no-cache。`f096559` 只出现在本地其他历史中，保留本分支的 Close 语义 |
| 180cfa6 2069ef9 6559503 72f8828 1aaca39 | Decompression / WireDownload | gzip、deflate、br、zstd 的完整、截断、提前关闭、读期间关闭及重复关闭。旧版默认选项与 v3 有差异 |
| b04b895 d74b2ce b3d0d9e 1e34ab9 c8b8f64 | TransportSettings | 现行 Transport 接口的设置值、优先级和克隆，各系统的请求方法与 Accept。原 Client 递归包装已移除 |
| 66c121d bc78220 23dae15 682cde2 1aaca39 b79e020 | DigestFields | 逗号、空白、转义引号及缺少 nonce。无 qop 与显式列表分别核对，另有本地挑战往返 |
| 945f57e 806ae0b e3b07ec ebe4e19 3ab7af1 bc2bf86 8d3a134 0e377e6 4a51c79 fdf73b1 | TLSConfig | H1/H2、标准与自定义握手、克隆前后，可信证书必须有已验证链，空根池必须给出未知签发者错误。另见下方的连续握手与配置测试 |
| 2b95fc5 3885b33 2c106f4 9059ed0 6bfbd55 dddb43c 6b77018 | RetryOrdering / Cancellation | 逆序和短路、原错包装、取消与有限预算 |
| 694e092 0bea1b5 2457ccf | AsyncDump / DumpClones / Dump / ParallelRepresentation | 异步任务清空、克隆及文件归属，分片失败不发布损坏结果。旧版全局方法已删除 |
| d56ac37 e8e7f09 910cc4e | Multipart / MultipartReaders | PATCH 含表单与文件，文件工厂能重放，短读和已知长度检查互不影响 |
| 26944a3 d2bad81 | Trace | 五个阶段分别取唯一最大值，三个时间量级都能选择对应的阶段文字 |
| f172c24 960df60 | WASMFetch | js/wasm 编译分支、自定义拨号回退、Fetch 选项与四种长度的请求体 |
| 4a6fedc 2d870a3 6b480f8 7e40b68 f0c0c12 | ProxyTLS / TLSConfig / TLSDeadline | HTTP 与双协议 HTTPS 代理、标准与预设握手、自动或强制 H1/H2。每对请求复用一条 CONNECT 隧道，信任根来自本地夹具。自定义拨号返回延迟握手的连接时，起止回调各一次。交替直连与代理、选择错误、目标拒绝 h2 和超时单独核对 |
| 本次兼容性复核 | EmptyBody | 空正文的公开具体类型保持不变，nil、req.NoBody 和 http.NoBody 都发送 0 长度且不改调用者的 Body |
| 0d788a9 eb3e237 ac80277 57c9644 | H3 / Qlog | 与当前 quic-go 的事件接口一起编译，核对七类接收帧的长度、SETTINGS 三态和关闭。拒绝请求后至多重试一次，重建的请求体也有明确归属。模拟开流乱序，到达 GOAWAY 上限的实际流号不得登记 |

浏览器配置的连续握手见 `TestUpdatedBrowserTLSProfiles`、`TestSetTLSFingerprintSpecFactoryConsecutiveHandshakes`、`TestUTLSCloneUsesIndependentTLSConfig`、`TestUTLSVerifyConnectionAndExplicitServerName` 和 `TestTLSConfigToUTLSPreservesClientSemantics`。

两个分页示例均有 `TestPaginationInvariant`，覆盖空表、整页、跨页首项和并列。`TestUploadPrefix` 检查上传中断后已保存的文件。上传回调的两个独立模块分别用 `TestSlowReaderBounds` 检查游标边界、`TestUploadCompletion` 检查读错不能返回成功。

## 历史边界与复核方法

本地仓库非浅克隆。以 `0d788a9` 为当前分支起点，可达 1,100 个提交。所有引用与 reflog 合计 1,334 个，含 59 个合并、1 个根，另有 220 个标签。合并按第一父提交比较且关闭重命名推断，821 个提交触及非测试 Go 文件。其中 772 个至少增删一行非空且不以行注释开头的内容。按变更行序列去掉重复，得到 653 组候选补丁。纯移动、重构及块注释也会进入这个集合。

```sh
git rev-list --all --reflog --count
git log --all --reflog --root --diff-merges=first-parent --no-renames --format='%h %s' --name-only
git log --all --reflog --root --diff-merges=first-parent --no-renames -U0 -- '*.go' ':(exclude)*_test.go'
git for-each-ref --format='%(refname:short) %(contents:subject)' refs/tags
```

逐项检查了生产 Go 变更标题，回看修复候选、原清单中的缺口及部分无明确标题的变更。去重时仅取增删行，过滤空白行及去除前导空白后以 `//` 开头的行。其余行保留正负号、缩进和顺序。表内短哈希便于在本仓库定位证据。属性针对目前的可观察行为，未逐个回退历史工具链，也未把标题或补丁组数作为已修复缺陷总数。未拉取远端私有或已消失记录。

用以下大小写不敏感的正则复核标题。在上述有生产代码增删的候选中命中 131 个提交，106 个在上表有关联，25 个在下表归类。额外检查了不满足正则的提交，例如变更未写明原因的重试顺序和上游同步。标题筛选会同时漏报和误报。

```text
(fix|[, ]bug|\bresolve\b|wrong|incorrect|hang\b|leak|\black\b|panic|crash|repair|invalid|\bmiss|regress|data race|修复|丢失)
```

| 归类 | 来源与未覆盖范围 |
| --- | --- |
| 已移除的契约 | 99135ad a8ad30b ce0350c a2ae073 4637953 涉及旧版未发送表单的 GetBody、nil 接收者、格式化和全局 Do。Payload 检查当前字节正文可在发出前重读，无法等价执行旧版表单签名。Dump、WireDownload 检查保留下来的公开输出和上下文关联行为 |
| 历史构建矩阵 | 2c6be93 580c574 e035f7b e341469 7353d96 79007b2 db34124 011c0c2 7f08b30 与旧导入路径、Go 版本、quic-go 类型有关。当前编译和握手只证明所测依赖组合。3d70b6b、924664a 是依赖变更 |
| 文案和维护 | ab8fffd 1e6ea56 8077a61 932f293 f8e7825 08861d9 03e61d6 8ef0608 c47904c 6d5de1d 9479f86 34bd522 15ce662 d323afd a7293c9 97a292b fbb2272 17f175a 6207ae5 e2e234e 6b00f47 bcbe4cb b1d150c a7f7e9c 75ec921 f137cad 4bf5ea8 7f11e9f cdb5640 2342cc5 主要为注释、改名、示例与静态检查。用构建和静态检查核对，未为错别字虚构运行时属性 |
| 需要进一步归因 | 0bd933e 只添加早期测试夹具。大批量上游同步可能隐含多个独立修复。1aaca39 b6e72c2 中示例的所有输入尚未穷举。2dc8a4c 8e831a3 3d23c9e 57f55af 属于分诊记录，报告编号不能单独证明已修复。 |

因此这里没有“全部历史缺陷均已属性化”的结论。
