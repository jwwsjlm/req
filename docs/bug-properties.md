# 历史缺陷与属性测试

本轮按协调会话的收拢要求交付阶段清单。**20 个默认测试通过，4 个独立诊断测试稳定复现原基线失败。** 下表将同一行为的移植和合并归为一行，复合修复按可核验行为拆开。已落实 59 项行为判据，其中 55 项通过、4 项失败。它们共享测试，不等于 59 个独立根因，也不是全史覆盖率。

## 范围与复测

2026-12-25 本地仓库非浅克隆，所有引用及 reflog 共 1,333 个提交，含 59 个合并、1 个根。当前分支可达 1,099 个。检查了 220 个标签（17 个附注）、历史分诊记录、维护文档、测试名和补丁。未访问外网，无法确认远端独有记录。按以下命令生成历史，合并按第一父提交比较，再核对合并差异。

```sh
git rev-list --all --objects --missing=print
git log --all --reverse --topo-order --root --diff-merges=first-parent --no-renames -U0
git log --all --cc --merges -- '*.go'
git for-each-ref --format='%(refname:short) %(contents:subject)' refs/tags
```

按补丁中非空、非整行注释的非测试 Go 增删行初筛 771 个提交，其余含测试变更 109 个、其他 453 个。两表及待办共引用 180 个不同提交（174 个初筛、6 个其他）。**尚有 597 个初筛提交未逐个归类**，另 556 个非初筛提交未在表中归因。可用上述日志排除本页已列短哈希继续核查，先查批量同步、删除的测试和无明确标题的改动。尚未得出全史去重缺陷分母。未逐个回退旧版本，以标准库反解、独立计算、事件计数和资源状态为判据。

独立副本保留 `b6e72c2` 上已有的 19 处未提交文件变更和 `internal/http3/qlog_test.go`，含 quic-go v0.67.0 与 qlog 修复。排除本轮其他开发者的变更，只加本页测试。Windows amd64、Go 1.27.5、`GOPROXY=off` 下在独立副本和共享工作区分别运行。后两项 HTTP 协议测试用本机回环或内存连接。

```sh
go test -mod=readonly -timeout=90s -count=10 -shuffle=123 -run '^TestHistorical' ./...
go test -mod=readonly -timeout=90s -race -count=5 -shuffle=123 -run '^TestHistorical' ./...
go test -mod=readonly -timeout=90s -tags req_known_failures -count=3 -run '^TestHistorical(RetryCookies|DecodeSplit|KnownMultipartLength|ParallelCompletion)$' .
```

前两条均通过。最后一条刻意运行诊断，两个环境各 3 轮均仅出现下列 4 项失败，退出码 1。没有改生产代码或跳过原有用例。竞态检测仅覆盖实际执行路径。六个独立示例模块各运行 `go test -mod=readonly -timeout=30s -count=1 -run '^TestTraceProviderOTLP$' ./...`，仅追踪示例执行已有测试，其余只编译。

## 原基线仍失败

表中后缀均加前缀 `TestHistorical`，诊断见 [known_property_test.go](../known_property_test.go)。并行下载曾在多轮竞态检测中真实超时，现以受控调度重放，避免默认套件挂起。

| 来源 | 后缀 | 输入、预期与实际 |
| --- | --- | --- |
| 47d3033 → 9454280 #353 | RetryCookies | 1–3 次重试，每轮应只有 local=r 和 shared=c 各一份，第二次起公共值重复 |
| 4c03790 #535（仅上游） | DecodeSplit | `<meta charset=gbk>` 后 D6 D0 表示“中”，首读只含 D6 时乱码，尾串空、x、yz |
| e39eaa0 #160 → 45ea514 | KnownMultipartLength | 1/512/513 字节文件，发送时 ContentLength 应等于实际 multipart 长度，实得 0 |
| 694e092 | ParallelCompletion | 并发数 1–4，每次先发布后从任务表取，合并第 N+1 段后通知阻塞。虚拟时钟限 1 秒，调用 stop 后等待退出 |

## 默认属性

下表各后缀均加前缀 `TestHistorical`。按文件定位到 [请求](../request_property_test.go)、[响应](../response_property_test.go)、[重试](../retry_property_test.go)、[客户端](../client_property_test.go)、[H2](../internal/http2/transport_property_test.go)、[H3 和 Qlog](../internal/http3/qlog_property_test.go)。输入为确定性生成的边界、组合或调度。

| 来源 | 后缀 | 触发域和判据 |
| --- | --- | --- |
| 48e2904 #90 | URL | 空查询表、重复键、转义值重复 0–5 次，解析后逐值与 url.Values 相同 |
| 9a27463 | URL | http/https 补 scheme 后仍有原主机，查询值不丢失 |
| 1aaca39 | URL | 基础路径带 0–5 个尾斜杠，空路径原样保留，其余按单斜杠拼接 |
| 1aaca39 | Headers | 公共切片长 1–8 且预留容量，两个请求追加与修改互不污染 |
| 2dd79a9 dbb8317 #153 | Payload | GET 开关 × HEAD/OPTIONS/POST × 空串及特殊字符，正文和重放函数同时保留或移除 |
| 4c18d7e | Payload | 空值、空格、加号、非 ASCII 表单，类型和正文符合 url.QueryEscape |
| 7e8e5f4 #333 | Payload | 强制 multipart 再关闭，表单恢复普通编码 |
| df2d3d4 ad9fd1e #265 | Payload | 同一结构体按公共 JSON/XML 类型编码，标准库反解等于输入 |
| ae5462a c241dd0 | Multipart | 无其他字段也能读到完整文件，含零长度和 511/512/513 字节 |
| 34313bd 362f34c | Multipart | 文件与文本共存，标准库依序读到文本、文件、EOF |
| e0a8d38 10c1189 | Multipart | 磁盘路径、字节及 reader 的字段名和文件基名不变 |
| 767a6b9 5323efe #300 | Multipart | 文件与字节源重放 3 次，每次内容逐字节相同 |
| ba3ab25 e3a4bfb | Multipart | 回调间隔 1 小时，非空文件结束恰好报告完整长度 |
| 45ea514 88a888d d34ebe5 #433 | Multipart | 0–32769 字节不缓存在 Request.Body，已知长度与实际编码一致，未知时为 -1 |
| 694e092 | MultipartErrors | 0–4 对前置字段，打开文件失败经管道传回原错，奇数项拒绝 |
| 45ea514 | MultipartErrors | 1–4 次重试拒绝一次性 reader，另校验缺失字段组合的错误 |
| c710b52 2a9647f | Response | 0、1、511–513、8193 字节和 5 类长度提示，缓存不预读，重复读取只关闭一次 |
| 333d103 | Response | 相同长度域下末尾读错，返回值和缓存都保留已读前缀 |
| 6e38959 #152 | Result | 自动读取后，200–599 的底层正文仍可完整读取 |
| 0f702b4 | Result | 101/199 信息响应不自动读取或关闭 |
| f6d8ca3 2ab7eb5 f51cc13 | Result | 关闭自动读时仍解码结果，XML、JSON、空及未知类型选择正确 |
| 36341da 795e668 a50ca79 | Result | 值、指针、空指针、二级指针和 nil，成功或错误目标正确，Into 回填二级指针 |
| 890b503 c64918d | Result | 400/404/500/599 的 Into 返回状态错误且不改目标，2xx/3xx 可解码 |
| 2cd0d98 dfcc12c #406 | Limits | 上限 1、2、511–513、4096 的 ±1，HEAD 不按提示误拒，已知超限不读，未知超限只交付上限 |
| 02374e7 972c11d 5981b1f | Download | 缓存和流式两种下载各 5 个负载，嵌套文件完整且下载结束可删除 |
| 2ffcfc5 67b393b #210 | Retry | 预算 0–4，失败 0–5 次，尝试数为 1+min(预算,失败数) |
| 468f407 5ed1935 7cd661a | Retry | 请求前失败与 503 同一预算，失败耗尽时保留请求和错误 |
| 0e11a19 #98 | Retry | 每轮钩子修改查询参数，下一次发送的编号与实际尝试一致 |
| bc28d01 d84cba7 #243 | Retry | 请求级 Cookie 每轮恰好一份，公共 Cookie 另见隔离项 |
| 214b495 9336939 059a0ee 28436eb 9e2d4b1 | Retry / Failure | 重试、传输失败、解码失败时，1–4 个客户端响应中间件都执行 |
| b064bf0 868660c ac9ac4d 45ace4b | Failure | 请求前、取正文、传输、解码、首个后置钩子失败时，Send 与 Response.Err 一致，后续 nil 不覆盖 |
| a8de26d f927183 64b3c41 895cbd0 4994a59 6ff4285 | Failure | 无底层响应时状态未知，头为空，Into 返回原错误 |
| 694e092 | Retry | 禁用自动读时每次重试前关闭上一个正文，最终正文留给调用方 |
| 5d1cb2b b4352e0 6b77018 | Cancellation | 虚拟时钟延迟 1ns、1ms、1min 取消 1h 退避，立即退出，包装取消也不重试 |
| ca13a83 490ffb5 | Clone | 1–5 层包装，子客户端修改重试、查询、头不改变原客户端 |
| 314aef5 1b84d71 #233 | Clone | 克隆的两层中间件链按逆序各执行一次，命中子客户端的拨号器与响应钩子 |
| 2522eb2 d9fef28 abc4962 | Clone | 请求前修改先于客户端包装，传输包装可见公共头和 Cookie |
| 2ecb93d e9938ff d702aad 08cabbc | Clone | 接口型 Jar 工厂创建、克隆、清理各调用一次，清理不影响父客户端 |
| 19d3d87 | Redirect | 301/302/303/307/308 不跟随时保留首次正文及状态，无额外错误 |
| b144240 db983bb #489 | Redirect | 三类目标域 × 五种跳转，仅跨派生域清除选定字段，其他字段保留 |
| 694e092 | Parallel | 1/2/4/7 工作者，HEAD 长度 -1/0 正确报错，分片数不超过并发数时按序合并，关闭并清理 |
| 831992b | Trace | DNS 未完成时用结束时间，完成后用 DNS 耗时，三个时间量级 |
| be24aaa #214 | Trace | 未读完时使用请求返回时间，已读完使用接收时间 |
| 694e092 | Trace | 4 个并发写入方各更新 DNS 16 次，同步快照时长非负，配合 -race |
| ebb4e35 9f36cf3 ca6f36d | Dump | HTTP/1.1 和 HTTP/2 各 4 个标记，客户端与请求分别收到对应头和状态，更改选项后保留输出 |
| 694e092 | Dump | 禁用、替换输出或请求失败均关闭自有文件，克隆不关闭原文件 |
| 16f0680 #275 | H2 | HPACK 动态表 4096–131072，解码对端同大小表更新和头字段 |
| 7b2415b #275 | H2 | 连接流量窗口独立于不同的流级窗口，收发值符合初始窗口加各自增量 |
| e8ed815 #181 | H2 | 16 个并发奇数流 ID，仅返回各自活跃请求，中止后不可见 |
| 43a4efb 5754208 #491 | H2 | GOAWAY 等 4 种错误 × 1–9 字节，重放新正文或拒绝不可重放请求。只验证重试判定层 |
| 2abac7b 7c46314 | H3 | 本地 QUIC、四组 SETTINGS，响应关联原请求、TLS h3 和原路径正文 |
| f1c7141 dcdcd1a 8bf45da | H3 | 0/1/15/32 个扩展设置，压缩开关影响请求，字段长度上限反映到 SETTINGS |
| 工作区 qlog | Qlog | Datagram/ExtendedConnect 缺失、0、1 交叉 7 种长度，解码三态准确且扩展映射独立 |
| 工作区 qlog | Qlog | 1/2/8/32 个并发写入，取消恰好关闭一次，随后写入不转发 |
| 工作区 qlog | H3 | 实际 FrameCreated 按 QUIC 变长整数独立计数，帧长度不含单向流类型，载荷长度不含帧头 |

已有随机属性 `TestEncodeQueryParamsMatchesLegacyRandomized` 和 `TestSortKeyValuesMatchesLegacyAcrossHeaderCases` 分别用 seed 1 生成 500 和 200 轮，对照旧实现。另有 `TestCanonicalHeaderKeyEqualMatchesTextproto` 穷举字节。已复测，不重复计入新增项。

## 已定位但未完整覆盖

同一提交可以另有尚未验证的行为。以下按待办主题合并，不计为完成项。

| 来源 | 仍需核查的行为或限制 |
| --- | --- |
| 99135ad a8ad30b ce0350c a2ae073 c7e2ddf 1c31a65 b713f87 | v1/v2 的未执行请求、零值客户端、格式化及旧 Context API 已移除，不能等价断言 |
| 2c6be93 580c574 e035f7b e341469 7353d96 960df60 79007b2 011c0c2 7f08b30 eb3e237 ac80277 | 旧导入路径、构建标签、依赖接口变化需历史工具链和依赖矩阵 |
| 76f98fd ed97e94 addfc5e 8335591 51e7e9f 548f200 93b933a | 字符集选择、短页、异常类型和压缩标记未系统覆盖 |
| 71f7151 7f83158 4dd49b4 3da9823 787c86b 5a3fb09 9d5943a | 克隆与跟踪并发、下载回调上下文、默认 dump 选项仍需专门调度 |
| 4215f03 e6d3257 382b9b1 21697a2 da5269b 18c1609 62efe1e d673df0 fe9bec8 | Host、头规范化、代理、协议切换、拨号上下文尚无本轮生成测试 |
| c1755f3 422b280 0602357 4a167cb 6b77018 649861d 7cde489 | Alt-Svc 重写与并发、H3 gzip 回调和重复 dump 仍缺路由层验证 |
| e75d6fd 88db662 451dc9b c2a3bbf f670f32 a2c0d01 2652b4d 180cfa6 5754208 | 慢关闭、连接池、请求体关闭时序、gzip 和缓存连接错误回退待补端到端验证 |
| b04b895 d74b2ce | 原客户端递归包装已删除，现有 Transport 接口另测 |
| 66c121d bc78220 23dae15 682cde2 1aaca39 | Digest 解析和缺失字段仅有普通回归，未扩成属性 |
| 945f57e 4a6fedc 6b480f8 e3b07ec ebe4e19 bc2bf86 8d3a134 0e377e6 4a51c79 fdf73b1 b3d0d9e 1e34ab9 | TLS 配置及浏览器预设、连续握手行为尚未参数化 |
| 2b95fc5 3885b33 694e092 | 重试钩子包装错误、异步 dump 退出与异常分片清理仍须独立验证 |
| 1aaca39 b6e72c2 | 六个示例只检查构建及已有 OTLP 用例，分页与上传未新增属性。Brotli 资源释放未扩为生成测试 |
| 2dc8a4c 8e831a3 3d23c9e 57f55af | 历史分诊记录中 #376/#397/#424/#437/#445/#457/#495 等未结项需复核触发条件，不把问题报告视为已确认缺陷 |
