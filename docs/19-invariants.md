# 19. 请求库的不变量、证明与可重放反例

验证基线是工作区中已升级到 `quic-go v0.67.0`、含 qlog 修订和 `internal/http3/qlog_test.go` 的未提交版本。用 `git hash-object` 核对 `go.mod`、`internal/http3/{client,conn,frames,qlog,qlog_test}.go`，依次以 `d7df6066`、`bbf95e45`、`e14972d7`、`ddbf425a`、`f2572403`、`1178ee4f` 开头。基线验证保留上述修改，隔离同期其他任务的改动。正文中的源码行号已按集成版校对，基线和集成版均观察到 X1–X16。

**优先复核 X5、X6、X10、X11、X14。** 分别涉及输出创建失败时的响应体、分片下载静默重复、取消时的引用计数、HTTP/3 响应体和 Alt-Svc 并发读写。末尾给出全部 16 条反例与命令。反例针对列出的候选命题，有些是比公开契约更强的直觉，不能直接当作 16 个已确认的产品缺陷。

## 读法和范围

- **P** 为实现层的手工推导。每行默认量化为“对该域内任意输入、任意合法有限执行前缀”，在函数出入口或指定同步点观察。单次函数按分支穷尽，多步过程从构造状态归纳。记 `a → b` 为一次转移。只要出现前提外路径，结论即停止适用。未交由证明器验证。
- **M** 为有限模型和实现逐步对照。**T** 为普通编译、测试或一次观测。**X** 给出一个使候选全称命题为假的轨迹。**U** 表示尚无结论。测试通过不扩大 P 的量词域。
- 除另述，使用构造器的正常初态，单个 Request、Response 和下载对象独占，Client、Transport 在并发使用前完成配置。回调不重入、不修改所证字段，Reader/Writer、context、锁、通道和 Once 遵守 Go 契约，整数运算可表示。证明返回值时假定相关调用返回，排除外部 panic 和进程退出。并发命题只依赖注明的同步，不假定公平调度。关闭次数指调用次数，不保证底层关闭成功。
- 根模块 `go list ./...` 的 21 个包由下文各节覆盖。`req` 为根包，协议节文件相对各自目录，其他路径相对仓库根。另列六个嵌套模块的七个包和被通配符跳过的 `internal/testdata`。清单以状态机和接口边界为单位，未证明每个导出方法、每条平台分支或第三方实现。

## req 的配置、发送和重试

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P01 `Client → Request`，`client.go:37–50,101–105,1721–1819`，`retry.go:61–72` | 顺序设置默认客户端时，nil 保持原指针，非 nil 直接替换。新 C 初始超时 2 分钟。R 的重试配置若非 nil，计数相同而条件和钩子槽独立。Clone 从空切片 append 全部元素，逐项相等，改任一槽不改原槽。函数闭包的环境仍可共享。 |
| P02 `Client.Clone → Transport.Clone`，`client.go:1721–1754`，`transport.go:829–889`，`internal/transport/option.go:180–190` | 克隆的 http.Client 指向新 Transport。按构造顺序，先建新传输和 Options，再重绑包装链、HTTP/2 选项和握手回调，原来有 HTTP/3 才重新启用。连接池未复制。路径表、Header、重试和中间件槽独立。Cookie 切片内指针、Writer、闭包可能共享。仅当 jar 工厂返回新实例才可推得 jar 独立。 |
| P03 `Do → do → Send`，`request.go:910–927,974–1068` | 对每次正常返回，Do 的 Response 非 nil。首个上下文非 nil 才覆盖。预存错误、允许重试且标记不可重放均构造错误响应并短路。其余出口由 do 的 defer 补空响应，仅在原 Err 为空时补错误。Do 的 defer 逆序先关 dump 输出再记返回时刻。Send 先写方法、URL，错误时调用已注册的 onError，返回当时的 resp.Err。 |
| P04 `RequestMiddleware → roundTrip → ResponseMiddleware`，`client.go:1772–1782,1973–1995`，`request.go:1000–1053` | 每轮只执行用户前置再内置前置的一个前缀，内置顺序为头、Cookie、URL、体、浏览器头。归纳步是 nil 进入下一项，首错进入 tryRetry 或退出，本轮不发送。全部通过才调用一次顶层包装器或 roundTrip。到达客户端后置循环后，所有项都运行，每个非 nil 覆盖 Err。请求后置循环逐项赋值局部 err，首错直接返回，nil 可覆盖局部错误。进入前保存的 canceled 为真时不会继续重试。 |
| P05 `RetryOption`，`request.go:929–970,1000–1053` | 令新请求最大重试数为固定 m≥0，第 k 次进入循环从 0 计。入口 `RetryAttempt=k≤m`。基例 0。唯一回边要求 shouldRetry 成功，故 k<m，prepareRetry 先加一，等待成功才返回循环。于是至多 m+1 轮，含前置失败，排除包装器内部调用、重定向和协议重试。等待失败可计一次而未发送。m<0 无此上界。 |
| P06 `shouldRetry → prepareRetry`，`request.go:879–987`，`retry.go:27–35` | 无选项、达到非负上界或 errors.Is(err,context.Canceled) 时为假。其余无条件列表时等价于 err 非 nil，有列表则倒序短路求或，初始默认值被首项覆盖。钩子也倒序，随后取间隔。指数退避仅当 `h=int64(min(float64(max),float64(min)·2^attempt)/2)>0` 且加法可表示时，因 Int63n(h)∈[0,h)，结果在 [h,2h) 纳秒。见 X2。 |
| P07 重试释放与取消，`request.go:879–903,953–996` | 到达 closeRetryResponseBody 且体存在，则此次调用最终 Close 一次。声明长度在 [0,2048] 时先 Copy 到 Discard，其他长度直接关，阈值不限制实际 Copy 字节数。间隔≤0 返回 ctx.Err，正间隔二选一且 defer 停表，同时就绪无优先级。只有等待成功才重置 dump 缓冲、已有 trace 和响应缓存三项。Err 保留规则见 X4。 |
| P08 URL 和头，`middleware.go:535–659`，`client.go:1906–1946` | 对互不嵌套、替换后不产生新占位符的键，首个匹配层替换全部实例，次序为请求原样、请求转义、公共原样、公共转义。解析及补 scheme 后仍相对才拼 BaseURL。查询合并先写公共再写请求，故同键取请求值，Encode 只读并排序，非空原查询另作前缀。Header 精确同键值切片长度为零才克隆公共值，发送再 Clone。Host 非空覆盖 URL.Host。Cookie 每轮追加见 X1。 |
| P09 请求体，`client.go:1475–1477,1914–1943`，`middleware.go:320–365`，`request.go:1232–1248,1270–1282,1361–1365` | HEAD、OPTIONS 及禁用载荷的 GET 清除 marshalBody、Body、GetBody。其余先 multipart，再普通表单、有序表单，前述均无才走 marshal。每个优先分支都 return。SetBodyBytes 在底层字节不变时每次工厂从偏移 0 开始。显式长度优先于 len(Body)。工厂出错立即返回，旧不可重放标记可阻止发送或屏蔽 http.Request.GetBody，见 X3、X7。 |
| P10 `RedirectPolicy`，`client.go:397–417`，`redirect.go:17–117,130–174` | 对 net/http 第 j≥1 次重定向检查，via 含 j 个既往请求，首轮 1，每跟随一次加 1。MaxRedirectPolicy(N) 仅放行 j<N，单独使用时最多跟随 max(0,N−1) 次，默认 N=10。NoRedirect 返回 ErrUseLastResponse。组合按顺序首错停止。SameHost 比较规范化主机，SameDomain 在至少三段时只去掉首段，均对比 via[0]。缺失才复制初始头，跨域删除策略在它之后执行才会删除刚复制的值。 |
| P11 `digestAuth`，`digest.go:78–137,168–199` | 对一次该包装器处理，第一次响应若未进入 401 挑战分支，二次发送数为 0。进入后处理原体、构造第二个请求，挑战解析或重放失败提前返回，成功仅再调用一次下层，第二次响应直接返回。故本层调用下层至多两次，不给嵌套重试总数作界。 |

## 响应、上传和下载

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P12 `Response → maxResponseBodyReader`，`request.go:1448–1456`，`client.go:1973–2023`，`response.go:66–93` | 有请求级上限则取它，否则取公共值。M≤0 或无体跳过。M>0 且非 HEAD 的已知长度>M 先关体、改 NoBody 并报错，余下包装。令 d 为累计返回字节数，n 为余额，初始 (0,M)。已有错误返回同错，空读不变。底层至多读 n+1，若读 b≤n 则转为 (d+b,n−b)，若超限则只交付 n 并锁存超限错误。恒有 d+n=M 且 d≤M。恰好 M 需再探读才能区分 EOF 与超长。限制发生在此读层，转换器仍可扩展输出。M1 检查边界。 |
| P13 `ToBytes → readResponseBody`，`response.go:311–364`，`client.go:1983–1988` | 每次按 Err、非 nil 缓存、无体、读取的顺序短路。实际读取分支 defer 关闭和缓存，成功才执行转换器，读或转换失败保存 Err。故无外部改写和重试清空时，第一次得到非 nil 缓存或错误后，后续调用不再读。返回切片可别名，转换器返回 (nil,nil) 不满足前提。长度提示仅影响容量。启用自动读取且非保存、状态>199、无错误才进入自动读取分支并恢复内存体。 |
| P14 结果分类，`response.go:151–162,214–258`，`middleware.go:368–423` | 默认检查器对有效状态码分割为 2xx 成功、≥400 错误、其余未知。parseResponseBody 在无底层响应或 204 时跳过相应解析。按状态选择目标，ToBytes 错误短路，解码成功才赋对应结果。自定义检查器不受默认分割约束。 |
| P15 `SetFile → SetFileUpload → writeMultipartFormFile`，`request.go:393–458`，`middleware.go:65–162` | 每个上传描述仅在参数名、文件名和工厂齐全时追加，遍历一步至多追加一个。SetFile 探测句柄在 stat 失败或读取后关闭，真正发送重新打开。工厂成功即 defer Close，即使重试 Seek、首读或写部件出错也执行。成功时首读写恰好 size 字节，未见 EOF 再复制余部。外层 defer 关闭 multipart writer，仅在原错误为空时采用关闭错误。 |
| P16 `multipartContentLength → multipartBody`，`middleware.go:165–258` | 同一合法 boundary、相同字段、确定的文件头与准确正文件长度、无写错误时，预估成功返回的长度等于编码长度。计数器起于 0，每次累加写入长度。字段、各部件头、终止边界与实际编码相同，文件内容以 FileSize 加入，逐部件保持总和。未知大小或类型回退未知长度。管道写端通过 CloseWithError 传播生产错误，未证明无人消费时能自行退出。 |
| P17 回调与输出，`middleware.go:438–531`，`client.go:1947–1965` | 每次正 n 使读写累计值增加 n，其他返回保持，故通知值单调。读端 EOF 且尚有未通知增量时补发，lastRead 随通知前进，重复零字节 EOF 不重发。写端恰达已知大小时越过节流。下载仅在装好 defer 后的复制出口保证调用 body.Close，见 X5。 |
| P18 `ParallelDownload.Do → handleTask → mergeFile`，`parallel_download.go:41–110,118–150,208–382` | 设 HEAD 长度 L>0，段长 S>0，浮点上取整等于数学值，任务文件和目录独占。首段从 0 开始，end=min(start+S−1,L−1)，下一段 start=end+1，故第 i 段为 [iS,min((i+1)S,L)−1]，无缝且不交。完成表在锁下发布，单合并者只取当前 i，成功后才 i++。若每段恰含所请求的同一版本字节，归纳得合并 k 段恰为原文件前 min(kS,L) 字节。缺少服务端条件时见 X6。 |
| P19 下载停止，`parallel_download.go:74–110,141–149,283–351` | 每次 ensure 成功重建通道和两个 Once，故同轮多条错误路径至多关闭一次 done、执行一次目录清理主体。首个可入队错误占一个缓冲位。分派中收到 done 可直接返回，不能推出所有 worker 已退出。显式 Writer 不由 mergeFile 关闭，自建输出文件成功才登记关闭。 |

## req 传输层、HTTP/1 与连接池

本节 `transport.go` 指根目录。区分三层计数，Request 的重试次数、连接池的拨号名额、协议内部的重发次数分别由不同的转移更新。

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P20 `RoundTrip → roundTrip`，`roundtrip.go:22–37`，`transport.go:1157–1346` | 在无自定义包装器的普通路径上，nil URL 提前报错并关请求体。Alt-Svc 检查早于部分后续校验。到达通常校验的非法方法、缺主机等分支关闭体并退出。进入带取消原因的子上下文后，错误退出执行 defer 取消，成功的替代协议路径主动取消该层，HTTP/1 则交给读循环管理。不能把返回响应头等同于读取已结束。 |
| P21 `readTrackingBody → rewindBody`，`transport.go:1350–1450`，`http_request.go:94–108` | didRead、didClose 初始均假，对应调用只置真。未触及体可直接复用，否则需要时先关闭再用 GetBody 重取，缺工厂或工厂失败不能重放。除 HTTP/2 缓存未命中特例，新连接错误不重试。复用连接未写出时需无载荷或可重取，其他路径还检查可重放性与读服务器错误或空闲连接关闭。可重放判断涉及 GET、HEAD、OPTIONS、TRACE 或幂等键和体条件。 |
| P22 `wantConn.tryDeliver / cancel`，`transport.go:1847–1884,1988–2062` | 对一个等待者，最多一次成功交付。初态 done=false、容量 1 的结果通道为空。持同一把锁，交付者只有未完成才能写入并封闭，取消先到则置完成，后续交付失败。若交付先到而调用者改走取消，取消路径可取走未领取连接归还。等待者退出不蕴含独立拨号已停止。 |
| P23 `queueForDial → decConnsPerHost → closeLocked`，`transport.go:2066–2179,3831–3849` | 正上限 H 固定、按 key 配对取得和释放名额时，逻辑计数 c∈[0,H]。初值 0，直接拨号须 c<H 才加一，满则排队。释放须 c>0，有有效等待者则移交且 c 不变，否则减一。连接首个关闭错误成为标志，重复关闭不再减。该计数包含拨号中，不能当作闲置套接字数。 |
| P24 `tryPutIdleConn / queueForIdleConn / CloseIdleConnections`，`transport.go:1457–1479,1563–1743` | 每次合规归还的 HTTP/1 连接至多被一个等待者领走。idleMu 内要么成功直送立即返回，要么受每键容量约束入表，从表中成功交付就移除。超总量从 LRU 淘汰。HTTP/2 可共享，过期清理可异步。CloseIdleConnections 置换闲置表并标记关闭，新取连接可清除标记，已在用连接及 HTTP/3 不在该表的保证内。 |
| P25 `persistConn.readLoop → bodyEOFSignal`，`transport.go:2923–3106,3899–3944` | 普通有体且不可写的 HTTP/1 响应，串行 Read/Close。closed 初假且只置真，首次非 nil 读错锁存，condfn 调过即清 fn。早关未见 EOF 则走 earlyCloseFn，向循环报告未完整读取。读循环只有收到完整 EOF 且 alive、未见连接 EOF、写请求完成等条件满足才尝试复用。无体分支可在交付前回池，升级连接单独处理。 |
| P26 消息边界，`http.go:30–64`，`transfer.go:410–472,515–535,617–658,755–771`，`transport.go:3145–3182` | 协议升级判定为状态 101 且 Upgrade 非空且 Connection 含 Upgrade。普通 1xx 计数从 0 逐次加 1，第 6 次报错。重复 Content-Length 去空白后不一致报错，通过检查的 HEAD、1xx、204、304 按无体处理。固定长度 L 交给 LimitedReader，每读 b 扣 b，余额正时遇 EOF 报 UnexpectedEOF。NoBody 的每次 Read 都返回 0 和 EOF。 |
| P27 `internal/chunked.go:46–146,180–239` | 正常编码中每个非空 Write 贡献十六进制长度、CRLF、同长数据、CRLF，空写不产生零块。Close 写零块行，最后空行需外层补。读端每块余额从解析值开始，每步最多取余额并扣实际值，清零后校验分隔符，提前 EOF 转异常。十六进制解析每轮乘 16 加当前值，至多 16 位，无效位报错。 |
| P28 文本与头，`textproto_reader.go:83–103,232–314`，`header.go:50–109`，`server.go:7–18` | 有限头预算逐项扣减，超过检查界限走错误出口。headerWriteSubset 只对未排除且名字合法的键写出，逐值替换换行并 trim，遇首个写错停止。值切片可与原表共享。复制缓冲池每次取固定数组全长切片，归还长度不符会 panic。 |
| P29 JS 构建，`roundtrip_js.go:63–75,117–124,235–247,305–313,369–373` | 配置拨号器或 Fetch 不可用时直接回到普通 roundTrip。Fetch 分支读取非空请求体，读取成功与错误出口都关闭。最终 select 选中取消时，有 AbortController 则调用 abort，返回 ctx.Err。响应与取消同时就绪没有先后保证。只做 WASM 编译。 |

### Alt-Svc、回退与地址

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P30 `internal/netutil/addr.go:10–39`，`internal/altsvcutil/altsvcutil.go:67–82,146–212` | 对普通 HTTP(S) 主机，显式端口优先，缺省按 scheme 取 80 或 443，JoinHostPort 负责 IPv6 方括号。ParseHeader 按项累加，出错不能把已有前缀视作完整成功。ConvertURL 在 URL 值副本上组合替代主机和端口，故原 URL 的路径与查询保持。 |
| P31 `pkg/altsvc.AltSvcJar`，`pkg/altsvc/altsvc.go:17–51`，`transport.go:627–657,694–755,947–1096,1115–1154` | 限串行、缓存项不外改。空表查询无结果，写键后查询未过期项返回所存值，过期按 Before 判定。普通升级路径按 authority 排除冷却中、已缓存、已挂起项，过滤 h3 并异步 AddConn，挂起项实际请求成功才晋升。冷却截止时间仅在晚于 now 时阻止再试。并发访问另见 X14、U2。 |
| P32 `HTTP/3 fallback`，`transport.go:947–1096,1115–1154`，`http3_settings.go:36–97,267–286` | 在允许回退的 HTTPS 失败路径，取消或截止错误被守卫排除，重放失败则不能向下重发。成功重放后使用禁用 HTTP/3 的分支，替代地址路径恢复原请求 URL，故此回退边不能立即自环。设定额外 SETTINGS 时把键值逐项复制到新 map，已有 t3 再取副本，调用者后改原表不影响这两份。 |

## HTTP/2

除公开参数外，本节相对 `internal/http2/`。

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P33 `clientConnPool`，`client_conn_pool.go:140–255` | 对所有键 k 和连接 c，完整加删操作后 `count(conns[k],c)=count(keys[c],k)∈{0,1}`。空表为 0。持锁 addConnLocked 遇已有边直接返回，否则双向各追加一次。MarkDead 以旧反向表列出且仅列出相邻键，各移除该 c，再删反向项。非邻接边不变。锁使并发临界区可按上述顺序归纳。M2 独立对照。 |
| P34 `GetClientConn → dialCall`，`client_conn_pool.go:42–130,262–281` | 普通可拨号分支每键同时最多有一个登记中的 dialCall。锁内先查现项，命中复用，未命中才新建并登记。完成后移除，结果写入先于 done 关闭，等待接收后可见。仅缓存未命中与单次专用连接另行返回或拨号。不同上下文复用已取消拨号有重新选择分支，不能从单次登记推出终生只拨一次。 |
| P35 `Transport.RoundTripOpt`，`transport.go:447–499,519–563` | 对单次该循环，第一次 retry=0，每次回边加一，只有 retry≤6 且错误可重试、请求可重建才回边，故最多 8 次 cc.RoundTrip。缓存限制、等待时取消或重建失败可提前结束。上界不包含取连接函数内部重选。 |
| P36 `ClientConn → clientStream`，`transport.go:176–188,801,924–981,1022–1041,1255–1259,1436–1444,1672–1690` | 初始 ID 为 1 或范围内正奇数，偶数向上规范化。每次分配取当前 ID，再加 2，故无溢出且通过可用性检查的第 i 次分配是初值+2i，互异且为奇数。GOAWAY 状态阻止后续普通可用性检查通过。预留成功加一，递减守卫使计数非负，不能推出一次请求恰消耗一个预留，见 X8。 |
| P37 流中止，`transport.go:337–372,1370–1400,1600–1668` | abortOnce 初未执行，首次中止登记错误、关闭 abort 并唤醒等待，后续不重关。请求体关闭用锁内 reqBodyClosed 标记协调，已有关闭任务时清理等待其完成，再结束流。标记先于异步关闭发布，故中止可见不等于体已关完。 |
| P38 `inflow / outflow`，`flow.go:21–75,91–120`，`transport.go:2721–2779` | 定义入站信用 C=avail+unsent。两个不同窗口同时足够才各扣帧长，否则都不动。退还 x 后无论暂存还是合并发更新，C 均增加 x，因为转移只将 unsent 搬至 avail。故 C=初值−累计成功取用+累计退还。正常 DATA 立即退填充，写管道失败另退连接数据额。出站有父窗口时可取量为二者最小值，合规取用同步扣两者。限合法 31 位窗口和成功更新，未证全局收支平衡。 |
| P39 `dataBuffer → pipe → transportResponseBody`，`databuffer.go:80–149`，`pipe.go:35–184`，`transport.go:2593–2669` | 空缓冲 size=0，尾写 n 增 n，头读 b 减 b，整块耗尽才退池，故未读量等于写入减读出。pipe 锁内先查强制中断，再取缓冲，再查正常关闭，最后等待。Done 只关一次。已知长度体在超出时截断并锁存错误，提前 EOF 且剩余正时报 UnexpectedEOF。Close 断管、终止流、按未读量退连接窗口，获取写锁可能等待。见 X9。 |
| P40 `Framer` 和公开参数，`frame.go:515–530,587–620`，`http2.go:59–79`，`headermap.go:92–105`，`transport.go:2481–2493`，根 `http2/priority.go:22`、`http2/setting.go:10–52` | 正常帧顺序检查下，未结束头块记录流号，下一帧须同流 CONTINUATION，END_HEADERS 清除此约束。读下一帧使上一帧借用数据失效。普通线头名逐字符要求 token 且无大写，空名失败。1xx 计数第 6 次拒绝。公开 PriorityParam 的零判定由字段零值决定，SettingID 名称按已知映射或未知分支给出，不能据名称推断设置已生效。 |

## HTTP/3 与 qlog

本节相对 `internal/http3/`，只推导本库处理的 HTTP/3 事件和调用次序。

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P41 `Transport.RoundTripOpt → getClient`，`transport.go:135–247,312–370,457–464,508–527,541–550` | 初始化由 Once 至多执行一次。每个地址在 clients 中同时最多登记一个当前项，锁内命中则复用，未命中且只许缓存则报错，否则登记并异步拨号。dialing 关闭发布拨号结果，缓存命中也可能仍需等待。AddConn 取得引用后立即减一，实际 RoundTrip 要等拨号成功才登记 defer。取消反例见 X10。按地址移除不证明旧引用已消失。 |
| P42 `doRoundTripOpt → canRetryRequest`，`transport.go:249–300` | 子调用的 isRetried 只能 false→true，true 出错直接返回，故每个入口至多两次 clientConn.RoundTrip。已观察取消不重发。开流不可用可用原请求，其他错误只有 RequestRejected 且无体或成功 GetBody 才越过守卫，后者拷贝请求再换体。 |
| P43 `ClientConn`，`client.go:169–247,288–398` | 特殊 GET/HEAD 0-RTT 方法通过请求副本改写，普通方法经过握手等待。扩展 CONNECT 另等设置或连接上下文。sendRequestBody 入口即登记 Close，长度 L≥0 时 LimitReader 余额逐次扣减，发出≤L，剩余经 Discard 计数，超长则取消写并报错，不保证短体报错。非 101 的信息响应计数从 0 开始，第 6 个取消读写并报错。 |
| P44 控制流，`conn.go:157–180,236–364`，`server.go:4–11` | 控制、QPACK 编码、解码三种单向流各有一次性原子标记，初假，只有一次 CAS 能成功。同一控制流首个被处理的帧须为 SETTINGS，先写设置再关通知通道，接收后可见。数据报能力还需后续检查。接受的 GOAWAY 请求流号可被 4 整除且不递增，首个给上界，以后更大即拒绝。开流检查与真正开流存在时间间隔。 |
| P45 `stateTrackingStream`，`state_tracking_stream.go:41–114,127–169` | 对非 nil 终止原因，用 (S,R) 表示 sendErr、recvErr 是否非空，初态 (0,0)。mx 内本位已置则不变，首次置位且对位为 1 才调用 clearStream。因此两侧都终止后恰调用一次，与先后无关。读写 deadline 错误不置位。队列从空开始，未关接收且长度<32 才尾插，接收先弹队首再看错误，故长度≤32，已接纳项按 FIFO 出队，不承诺无丢弃。 |
| P46 数据报和编号，`protocol.go:59–90`，`conn.go:387–416`，`ip_addr.go:23–47` | 对 1≤s≤2⁶⁰，合法类型与发起方确定偏移 f∈{0,1,2,3}，ID=f+4(s−1)，s=0 返回 −1。收到的 quarter ID 通过界检查才乘 4，在流表查找，不存在就跳过。非空 IP 列表选择首个满足策略的地址，遍历无匹配退回首项。 |
| P47 `requestWriter / parseHeaders`，`request_writer.go:41–76,88–105`，`headers.go:49–145` | 编码共享缓冲在 mutex 内使用，所有退出由 defer 先 reset、关闭编码器再解锁，外部写发生在私有缓冲生成后。解码初始预算 B，每字段扣 name 和 value 字节长度加 32，负值拒绝。故接受前缀的总成本≤B。普通头出现后标记只置真，此后伪头报错，重复 Content-Length 要求字符串相等。伪头重复判断用非空字符串作标记，未推及空值重复。 |
| P48 `RequestStream → Stream → hijackableBody`，`stream.go:76–123,296–410`，`body.go:28–114` | 正常发送后 sentRequest 阻止重复发送头。数据读取受当前帧余量限制。若确实交付了包装体且声明 L≥0，读前切片不超过余额，读后扣 n，归纳总交付≤L。检测到余额耗尽仍有数据时用标志至多触发一次违规取消对。reqDone 非空时，首次 Read 错误或 Close 经 Once 关通道，后续不重关。体未交付情况见 X11。 |
| P49 `parseSettingsFrame`，`frames.go:197–267` | 长度>8192 拒绝，否则先 ReadFull，截短不成功。令 D 为已读键集，初始空，三个专用键由各自布尔位表示，其他键由 Other 的成员关系表示。每步必须读完两个 varint，命中 D 立即失败，8 与 51 还要求值为 0 或 1。成功步恰增加一个键，剩余字节严格减少，故成功恰消费声明载荷、键唯一、标志合法。仅成功出口在非 nil recorder 上调用一次 RecordEvent。M3 覆盖有限子域。 |
| P50 SETTINGS 写入，`frames.go:269–306`，`client.go:140–165` | 对可编码且 Other 不重复专用键的固定设置，payloadLen 从 0 累加每个实际发出键值的 varint 长度。Append 与之使用相同谓词，遍历顺序不影响和，故声明长度等于实际载荷长度。发送端 false 省略，接收端显式 0 经重编码可能消失。FrameCreated 早于外层写成功，不能据事件推断已送达。 |
| P51 `qlogRecorder`，`conn.go:89`，`qlog.go:21–55` | nil trace、旧接口明确拒绝 schema 或 AddProducer 返回 nil 时无 recorder。否则以非空 rec 开始，AfterFunc 登记 Close。以写锁内置 nil 为关闭点。RecordEvent 从检查直到下层调用结束持读锁，写锁必等此前转发结束。关闭点后新读看见 nil，所有 Close 中仅第一次能取到非空值并在锁外调用下层 Close，即使它报错也不会重试。并发读可重叠，要求下层支持并发且不回调关闭。取消发生不等于 AfterFunc 已运行，第二个 Close 返回也不代表底层 Close 已完成。 |
| P52 qlog 数据快照，`qlog.go:57–78,90–125` | 目标为新建零值 SettingsFrame。v0.67.0 的 int64 标志缺席写 −1，在场为真写 1，在场为假保留 0，三种情况穷尽。若复用非零目标则最后一项不成立。Other 由 maps.Clone 复制，头字段用等长新切片逐项复制字符串，已复制前缀逐步扩展到全长，原表和槽的后改不影响已建事件。旧版 v0.64.1 首先将缺席保持为 nil，在场赋指向 false 或 true 的指针。两个版本均经 M3 对照。 |
| P53 错误及 trace，`error.go:36–63`，`error_codes.go:33–82`，`trace.go:13–98` | nil 原样返回，识别到流或应用错误时复制 Remote 和码，其他错误原样。对非 nil 同类目标 Is 仅比较这两项，与显示字符串无关。追踪回调有 nil 守卫，fakeConn 的地址查询转发，其读写、关闭和 deadline 操作均 panic，不能作实际连接使用。 |

## 其余包与跨包边界

| 编号、包和位置 | 命题与推导 |
|---|---|
| P54 `req`，`client_impersonate_profile.go:58–89,116–164`，`client_impersonate.go:200–230,375–407,462` | 经 setBrowserProfile 切换时，先清理其管理的 HTTP/2 初始流号、优先级及 HTTP/3 设置，再逐键删除旧公共头并装入新基础头，按请求类别补缺省头。因此重置点后旧值不由这些槽继承，已建连接不在该转移内。 |
| P55 `req`，`client.go:1652–1706`，`transport.go:1487–1492`，`dns.go:89–94,142–170` | SetHosts 在安装拨号器时建有效表与无效表。拆地址失败即退，IP 字面量直拨，普通键先查无效表，再查有效表，缺失报 DNSError，命中用原端口。该模式在普通连接选择时拒绝代理。DNS-over-TLS 拨号器克隆地址列表，逐项尝试到首次 TCP 成功或返回最后错误，返回 TLS 包装不证明握手完成。 |
| P56 `internal/socks`，`socks.go:200–264`，`client.go:21–57` | 自行拨号与借用连接区分所有权。前者在连接建立后若 SOCKS 协商失败则关闭，成功才交给调用者，后者直接返回协商结果。上下文到期通过 deadline 或取消监听影响阻塞 I/O，依赖底层实现 deadline。 |
| P57 `pkg/tls`，`conn.go:14–43`，根 `tls_utls.go:48–122`、`tls_fingerprint.go:168–194`、`tls_info.go:28–40`、`transport.go:2251–2325` | Conn 是接口。绑定的握手闭包每次从本 Transport 克隆配置，固定 ID 的 Seed、Weights 在克隆函数内复制所指值。ParseTLSClientHello 先复制原字节，每次工厂再复制一次，故各次解析不共享输入存储。TLSInfo 对无响应、无 TLS 或无对端证书返回 nil，其他情况取首证书。异步握手放弃分支处理迟到连接，未证明外部钩子终止。 |
| P58 `internal/ascii`、`internal/header`，`print.go:14–61`，`header.go:40–42`，`sort.go:33–127` | ASCII 折叠比较先核长度，逐字节验证相同或折叠后相同，首个不等提前假，遍历完才真。排序 Swap 仅交换键值对，故排序前后多重集相同。顺序表重复键的最后一次赋值决定显式排名，不能由此推出所有未列键的稳定顺序。 |
| P59 `internal/compress`、`internal/charsets`，`reader.go:11–23`、`gzip_reader.go:21–40`、`zstd_reader.go:19–37`、`brotli_reader.go:20–32`、`charsets.go:21–57`，根 `decode.go:45–74` | 压缩分派按 gzip、deflate、br、zstd 精确选择，其他值走 nil 分支。gzip、zstd 初始化失败保存错误，后续读先检查该错误。Brotli 关闭委托底层。字符集选择先检查 BOM。HTML 起始标签必须包含字面量 `<`，缺少该字节时直接返回无匹配，其他输入照常扫描 meta，检测结果不能推出读计数或底层关闭正确，见 X12、X13。 |
| P60 `internal/dump` 与根 `dump.go:27–106`、`internal/dump/dump.go:138–182,204–263`，`transport.go:894–906` | 输出优先取具体部位、再取方向、最后全局 Writer。异步队列容量 20，投递前复制字节，故成功入队后修改源切片不改队列内容。Start、Stop 各受 Once 限制。已启动、所有生产者结束、写入返回时才可按停机路径排空，未保证并发 Stop 不丢数据或写入无错。 |
| P61 `req`，`trace.go:142–163`，`request.go:98–128`，`response.go:189–212`，`logger.go:43–65` | update 和 snapshot 持同一锁，快照中所列字段取自某一次完整更新之后或初态。无追踪返回零 TraceInfo，endTime 缺失时用返回时刻，TotalTime 无 trace 则优先用 receivedAt。禁用 logger 三种输出均为空函数，任意调用序列均不写日志。 |
| P62 `internal/header/request.go:23–57,60–112` | HTTP/2 和 HTTP/3 编码前先检查主机。普通 CONNECT 省略路径，其余仅接受以斜杠开头的路径或星号。FieldWriter 无排序要求时逐值发出，有排序要求时逐组缓存。Flush 遍历排序后的每组和组内全部值，完成后长度归零。单次调用、回调正常返回且不重入时，已冲洗的值不会因下一次空 Flush 再次发出。 |
| P63 `internal/common`、`internal/util`、`internal/tests`、`internal/testcert`，`error.go:7`，`util.go:10–44`，`reader.go:5`，`condition.go:8–16`，`file.go:16–17`，`testcert.go:46` | 公共取消错误由单一包变量构造。类型辅助函数按字符串包含关系识别 JSON/XML，不能据此证明内容有效。测试路径函数只拼接根目录与文件名，WaitCondition 仅在一次谓词为真时返回真，轮询结束返回假。测试证书辅助函数只替换指定文本标记。 |

## 示例和独立模块

路径相对 `examples/`，另标出的文档示例属于根模块。下表量化于单次指定调用，不依赖外部站点。

| 编号、包与位置 | 命题与推导 |
|---|---|
| P64 根 `docs/examples/basic_test.go:20–55` | fetchUser 先检查请求错误，再拒绝非成功状态，只有两关均通过才交付结果。TestBasic 的本地服务只验证 42 和 expand=profile 这一例。 |
| P65 `find-popular-repo/main.go:56–98` | 对非空首批成功响应，逐项比较保持已扫描前缀的最大星数。但停止条件读了命名返回字符串，首批结束时仍为空。跨页最大值见 X15。 |
| P66 `opentelemetry-jaeger-tracing/main.go:56–117`，子包 `github/github.go:15,48–86,94–127,160–172` | github.Client 嵌入 req.Client，分页请求带页号和每页 100，错误检查在结果使用前。跟踪路径建立 span 后 defer End，正常和错误返回均执行。主程序首次非空取首项，再对每批下标≥1 的项更新，归纳只得到这些已检查项的最大值，见 X16。 |
| P67 `upload/uploadclient/main.go:8–16`，`upload/uploadserver/main.go:12–32` | 客户端配置同名 files 的两个文件与两个字段。服务端解析失败或首次保存失败即 400，先前保存不回滚。成功前缀长度 k 每保存一次增一，全成功才报告数量和 200。客户端未检查完整结果。 |
| P68 `uploadcallback/uploadclient/main.go:10–47`，`uploadcallback/uploadserver/main.go:11–14` | SlowReader 从 0 开始，每次给出 min(缓冲长度,剩余量) 个 h，故累计≤10 MiB，耗尽后读 EOF，Close 无副作用。工厂重新起算。服务端 Copy 到 Discard 后忽略复制错误仍调用 200 响应，状态码无法证明读完。 |

## M · 有限模型与盲区

以下三个模型直接调用生产实现，用独立状态对照。测试源码带 `//go:build reqinvariants`，与历史属性测试无依赖。

| 模型和测试位置 | 枚举域、判据、实测 | 模型外 |
|---|---|---|
| M1 `state_invariant_test.go:21–49` | 数据为 abcd 长度 0..4 的前缀，M=1..3。每条轨迹含四个大小 0..3 的读操作，四进制穷举 5×3×4⁴=3840 条，共 15360 步。参考状态为源位置与终止错误，按可见前缀裁剪，逐步核对返回字节、errors.Is 与余额，全通过。 | 仅 strings.Reader，未枚举正 n 同时报错、阻塞、无限流及并发关闭。 |
| M2 `internal/http2/protocol_invariant_test.go:15–54` | 两键、两连接，4 个加边和 2 个删连接操作，六进制穷举 6⁵=7776 条，共 38880 步。参考状态为 2×2 布尔矩阵，逐步核对双向成员与行列长度，均相等。 | 只执行串行临界区操作，未覆盖拨号、关闭、等待和预留调度。 |
| M3 `internal/http3/protocol_invariant_test.go:27–74` | 单字节键值对集合为 {8,51}×{0,1,2} 加 (6,0)、(33,0)，长度 0..3。共 1+8+64+512=585 个载荷。按前缀扫描重复键与标志范围独立判定。105 个接受、480 个拒绝，接受项的 qlog 两标志均与对应版本的缺席、关闭、开启参考值一致。 | 未检查完整事件数量、其他字段、多字节 varint、截断、流分片或真实 QUIC。 |

## X · 已重放的反例

每行的“期望”是要检验的候选要求。给出触发所需的小输入和事件顺序，不主张全局最短。普通 HTTP 用本地 RoundTripper 替身。X8、X9、X11 在内部边界构造状态，证明该局部命题失败，未证明所有公网路径可达。X7 特意走 API 说明中的错误输入域。共 15 条带标签的测试加 1 个独立程序。**X 测试 PASS 表示观察到了所列现象**，修复后应单独复核并更新对应见证，不能将其作为产品契约。

| 编号和位置 | 输入与事件 | 期望与实际 |
|---|---|---|
| X1 `middleware.go:654–659`，`client.go:1944` | 公共 Cookie a=1，两次 GET 均返回 200，条件恒真，重试一次，间隔 0。 | 期望第二次仍一份。实测 `a=1` → `a=1; a=1`。公共列表非空使或条件每轮成立。 |
| X2 `retry.go:27–35`，`request.go:1744` | 最小和最大间隔均 1ns，取第 1 次退避值。 | 期望正参数返回有界时长。实测 half=0，panic `invalid argument to Int63n`，测试捕获。 |
| X3 `request.go:922,1232–1248,1270–1282` | POST 先 SetBody(strings.NewReader("a"))，再 SetBodyString("b")，允许一次重试。 | 期望按最新可重放体发送。工厂确实读到 b，但旧标志仍在，Do 报不可重放，RawRequest 为 nil。 |
| X4 `request.go:946–996` | 前置返回 first，重试钩子取消 ctx，等待 0。 | 若要求等待取消覆盖原错，则应返回 context.Canceled。实测 ctx 已取消、RetryAttempt=1，Do 的 Err 仍为 first，defer 仅补空 Err。 |
| X5 `middleware.go:484–531` | 200、长度 1、跟踪体 x，SetOutputFile 指向已存在的临时目录。 | 期望保存失败也关体。打开输出报错发生在注册 defer 前，返回时关闭计数 0，测试另行清理。 |
| X6 `parallel_download.go:208–232,245–351` | HEAD 长度 2，分段 1，并发 2，服务器忽略 Range，两次 GET 都以 200 返回 ab。 | 期望得到 ab 或明确报错。实际合并 abab，err=nil。顺序正确不能代替逐段内容校验。 |
| X7 `request.go:231–237,919`，`middleware.go:267–272,340–342` | POST 调 SetOrderedFormData("k")，仅一个键。 | 期望奇数项在发送前报错。首轮预检查已过，处理器只写 r.error。实测已发送一次，200、Err=nil，内部为 errBadOrderedFormData。 |
| X8 `internal/http2/transport.go:1255–1259,1436,1603–1606` | 构造并发上限 2、首 ID 1 的连接，两次 ReserveNewRequest 成功，模拟连接已关闭，执行一次 GET RoundTrip。 | 期望一次失败仅消耗一份预留，余额 1。写请求和清理各递减一次，得到 errClientConnUnusable、余额 0。 |
| X9 `internal/http2/pipe.go:111–116,161–169` | 空 pipe 先 CloseWithError(EOF) 再 BreakWithError(ErrClosedPipe)。 | 若跨两类关闭也保持首次错误，应为 EOF。实际 Err 返回 ErrClosedPipe，强制中断优先。 |
| X10 `internal/http3/transport.go:227–247,369,541–549` | GET，Dial 钩子取消请求后阻塞，直到 RoundTrip 返回才释放拨号。 | 期望已返回的等待者不再持有引用。实际 context.Canceled 且 useCount=1，退出早于 defer 注册。随后释放并关闭传输，未证明永久泄漏套接字。 |
| X11 `internal/http3/stream.go:382–410` | 已发请求、初始 responseBody=nil、AutoDecompression=true，QPACK 状态 200 后跟 DATA x，无编码头，字节 `01 03 00 00 d9 00 01 78`。 | 期望成功响应体可读 x。实测 ReadResponse 成功但 Body=nil，剩 3 字节。分支未填 s.responseBody，尾部用该字段赋值。 |
| X12 `internal/compress/deflate_reader.go:18–32` | 合法空 raw deflate `03 00`，ReadAll 再 Close。 | 期望关闭向下传递一次。解压为空且关闭成功，源关闭计数 0，测试清理源。 |
| X13 `decode.go:45–74` | UTF-16LE `ff fe 41 00`，首次用 8 字节零缓冲读取，与同一编码直接解码对照。 | 期望 n=4、`ef bb bf 41`。实测 n=8，尾随 4 个零字节。此例检测的是返回长度。 |
| X14 `pkg/altsvc/altsvc.go:29,51` | 新 jar，同键并发一次 Get 和一次 Set，程序见下。 | 期望读写有同步顺序。写端锁没有覆盖读端，启动与 Wait 之间两访问互无 happens-before。实测 race 报告命中上述两行。 |
| X15 `examples/find-popular-repo/main.go:56–98` | 页一 100 个不同仓库均 0 星，页二仅 best 有 1 星。 | 期望最大值 1。实际只请求 1 页，返回 0 星且无错。停止检查取了 len(repo)。 |
| X16 `examples/opentelemetry-jaeger-tracing/main.go:87–117` | 同 X15，第二页最高项位于下标 0。 | 期望最大值 1。实际请求 2 页却返回 0 星且无错。首项只用于首次初始化，每页循环都从下标 1 开始。 |

### T · 复核命令与结果

在仓库根使用 PowerShell。实测 Go 1.27.5、windows/amd64、CGO_ENABLED=1。根模块和六个示例模块解析到 quic-go v0.67.0。默认测试不编入五份专用测试。若实现已修复某个反例，单独核对对应 X 的差异。

```powershell
$env:GOFLAGS='-mod=readonly'
foreach ($m in @('.','examples/find-popular-repo','examples/opentelemetry-jaeger-tracing','examples/upload/uploadclient','examples/upload/uploadserver','examples/uploadcallback/uploadclient','examples/uploadcallback/uploadserver')) {
    go -C $m list -m github.com/quic-go/quic-go
    go -C $m test ./... -count=1 -timeout 3m
}
go test -race ./... -count=1 -timeout 3m
go test -tags reqinvariants . ./internal/http2 ./internal/http3 -run '^Test(ReqStateInvariant|PoolInvariant|ProtocolInvariant|QlogRecorder|QlogSettings)$' -count=1 -timeout 50s -v
go test -tags reqinvariants . ./internal/http2 ./internal/http3 -run '^Test(ReqStateInvariant|PoolInvariant|ProtocolInvariant|QlogRecorder|QlogSettings)$' -race -count=10 -timeout 2m
foreach ($m in @('examples/find-popular-repo','examples/opentelemetry-jaeger-tracing')) { go -C $m test -tags reqinvariants . -run '^TestPaginationInvariant$' -race -count=1 }
go vet -tags reqinvariants . ./internal/http2 ./internal/http3
```

- 基线和集成版的七模块默认测试通过。集成版根模块 12 包有测试，另 9 包显示无测试文件，后者只算编译。基线多出的三个包已在精简时移除。根模块 -race、指定标签测试及十轮 -race、两个独立分页测试、上述 vet 均通过。已有 TestQlogRecorder 和 TestQlogSettings 提供取消、关闭后记录和四种设置的普通测试证据。另在子进程环境 `GOOS=js GOARCH=wasm CGO_ENABLED=0` 执行 `go build ./...` 通过，未运行浏览器。
- 在集成版重放上述测试。X1–X13、X15、X16 的观察与基线一致。X14 单独重放两边都报告两处冲突，均属于同一对 map 访问。竞态检测只覆盖实际执行的路径。

### M3 双版本复核

在同一源代码隔离副本使用仓库外的独立临时 modfile。两个版本 `http3/qlog/frame.go` 分别在 v0.64.1 第 101–106 行和 v0.67.0 第 111–116 行定义字段。最初仅比较 int64 时旧版空载荷误判。现参照 `internal/http3/qlog_test.go:48–70` 按字段类型构造独立三态预期，DeepEqual 逐字段比较，仍检查全部 585 个载荷和接受总数。两版下列选择集均通过，包括各 10 轮 HTTP/3 竞态测试。仅旧版复核使用临时依赖配置。

```powershell
$old=Join-Path $env:TEMP ("req-proof-"+[guid]::NewGuid().ToString()+".mod")
Copy-Item -LiteralPath go.mod -Destination $old
Copy-Item -LiteralPath go.sum -Destination ([IO.Path]::ChangeExtension($old,'sum'))
go mod edit -modfile="$old" '-require=github.com/quic-go/quic-go@v0.64.1'
go mod download -modfile="$old" github.com/quic-go/quic-go@v0.64.1
foreach ($mod in @($old,'go.mod')) {
    go list -modfile="$mod" -m github.com/quic-go/quic-go
    go test -modfile="$mod" -tags reqinvariants . ./internal/http2 ./internal/http3 -run '^Test(ReqStateInvariant|PoolInvariant|ProtocolInvariant|QlogRecorder|QlogSettings)$' -count=1 -timeout 1m
    go test -modfile="$mod" -race -tags reqinvariants ./internal/http3 -run '^Test(ProtocolInvariant|QlogRecorder|QlogSettings)$' -count=10 -timeout 1m
}
```

### 单独重放 X14

将以下程序另存到仓库以外的独立临时目录，如 `$env:TEMP/req-proof/jar.go`。在仓库根的新 PowerShell 进程执行 `$env:GOMAXPROCS='1'` 和 `go run -mod=readonly -race "$env:TEMP/req-proof/jar.go"`。一次读写即可，单个 P 也不构成同步。观测到子程序退出码 66，go run 返回非零。故意触发竞态的程序与正常测试完全分开。一次未报错不能排除竞态。

```go
package main

import (
	"sync"
	"time"

	"github.com/jwwsjlm/req/v3/pkg/altsvc"
)

func main() {
	j := altsvc.NewAltSvcJar()
	entry := &altsvc.AltSvc{Protocol: "h3", Port: "443", Expire: time.Now().Add(time.Hour)}
	var wg sync.WaitGroup
	wg.Go(func() { j.GetAltSvc("https://example.test:443") })
	j.SetAltSvc("https://example.test:443", entry)
	wg.Wait()
}
```

## U · 尚未证明或未完成

1. **U1** 没有建立跨层任意调度下的活性证明，包括取消与定时器竞争、阻塞 Writer、复用时异步拨号、HTTP/2 收支与关闭、HTTP/3 扩展 CONNECT 等待以及下载错误后所有协程退出。X8、X11 尚无真实端到端连线见证。
2. **U2** `transport.go:746,1068` 的挂起 Alt-Svc 传输对象发布与读取仍需独立同步分析。X14 仅证明 jar 读写问题。未证明 HTTP/3 旧拨号按地址移除不会影响新项，也未证明网络栈、代理、QUIC 或 qlog 下游的全部实现。
3. **U3** `internal/testdata` 被 `./...` 跳过。基线与集成版单独 `go build ./internal/testdata` 报 `cert.go:40:20: undefined: os`，`go test -mod=readonly ./internal/testdata` 报 `cert_test.go:5:2` 缺少 `github.com/onsi/ginkgo`。该目录未改动，这两项单独检查均失败。
4. **U4** 未覆盖全部数值溢出、任意畸形帧、所有平台运行、外部服务、回调重入和用户并发修改配置。未在本轮修复上述既有反例。
