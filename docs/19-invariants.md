# 19. 请求库的不变量、证明与可重放反例

以 `0d788a9` 为历史基线。下面按模块记录 68 组命题及前提。P 号对应实现，M 号对应有限枚举，X 号保留触发错误的具体输入与事件顺序。

X1–X16 中，14 项有修复及正向回归检查。X4、X9 反驳了两条更强的猜想，维持现有的错误优先级。新发现见表尾。各项历史变更与属性的关联见[历史缺陷与属性测试](bug-properties.md)。

## 读法和范围

- **P** 为实现层推导。单步按分支讨论，多步从构造状态归纳，只在列明的入口、出口和同步点观察。[Z3 脚本](prove_invariants.py)另外验证标有 P 号的算术和状态转移子命题。每次先确认前提可满足，再检查前提与结论的否定是否不可满足。模型从源码手工提取，不能由模型可满足推出实际执行可达，也不能由其中一个引理推出整行或整库正确。
- **M** 为有限模型和实现逐步对照。**T** 为普通编译、测试或一次观测。**X** 给出一个使候选全称命题为假的轨迹。**U** 表示尚无结论。测试通过不扩大 P 的量词域。
- 除另述，使用构造器的正常初态，单个 Request、Response 和下载对象独占，Client、Transport 在并发使用前完成配置。回调不重入、不修改所证字段，Reader/Writer、context、锁、通道和 Once 遵守 Go 契约，整数运算可表示。证明返回值时假定相关调用返回，排除外部 panic 和进程退出。并发命题只依赖注明的同步，不假定公平调度。关闭次数指调用次数，不保证底层关闭成功。
- 根模块 `go list ./...` 的 21 个包由下文各节覆盖。`req` 为根包，协议节文件相对各自目录，其他路径相对仓库根。另列六个嵌套模块的七个包和被通配符跳过的 `internal/testdata`。清单以状态机和接口边界为单位，未证明每个导出方法、每条平台分支或第三方实现。

## req 的配置、发送和重试

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P01 `Client → Request`，`client.go`，`retry.go` | 顺序设置默认客户端时，nil 保持原指针，非 nil 直接替换。新 C 初始超时 2 分钟。R 的重试配置若非 nil，计数相同而条件和钩子槽独立。Clone 从空切片 append 全部元素，逐项相等，改任一槽不改原槽。函数闭包的环境仍可共享。 |
| P02 `Client.Clone → Transport.Clone`，`client.go`，`transport.go`，`internal/transport/option.go` | 克隆先创建新 Transport 和 Options，再重绑包装链、HTTP/2 选项和握手回调。原来有 HTTP/3 才重新启用。池不复制。路径表、Header、重试、中间件槽、Cookie 结构和 Unparsed、dump 选项分别复制。查询和表单保留有键无值、nil 及空切片的区别。Writer 和闭包环境可以共享。只有 jar 工厂每次返回新实例，才能推得 jar 独立。 |
| P03 `Do → do → Send`，`request.go` | 对每次正常返回，Do 的 Response 非 nil。首个上下文非 nil 才覆盖。预存错误、允许重试且标记不可重放均构造错误响应并短路。其余出口由 do 的 defer 补空响应，仅在原 Err 为空时补错误。Do 的 defer 逆序先关 dump 输出再记返回时刻。Send 先写方法、URL，错误时调用已注册的 onError，返回当时的 resp.Err。 |
| P04 `RequestMiddleware → roundTrip → ResponseMiddleware`，`client.go`，`request.go` | 每轮只执行用户前置再内置前置的一个前缀，内置顺序为头、Cookie、URL、体、浏览器头。归纳步是 nil 进入下一项，首错进入 tryRetry 或退出，本轮不发送。全部通过才调用一次顶层包装器或 roundTrip。到达客户端后置循环后，所有项都运行，每个非 nil 覆盖 Err。请求后置循环逐项赋值局部 err，首错直接返回，nil 可覆盖局部错误。进入前保存的 canceled 为真时不会继续重试。 |
| P05 `RetryOption`，`request.go` | 令新请求最大重试数为固定 m≥0，第 k 次进入循环从 0 计。入口 `RetryAttempt=k≤m`。基例 0。唯一回边要求 shouldRetry 成功，故 k<m，prepareRetry 先加一，等待成功才返回循环。于是至多 m+1 轮，含前置失败，排除包装器内部调用、重定向和协议重试。等待失败可计一次而未发送。m<0 无此上界。 |
| P06 `shouldRetry → prepareRetry`，`request.go`，`retry.go` | 无选项、达到非负上界或 errors.Is(err,context.Canceled) 时为假。条件倒序短路求或，无条件时等价于 err 非 nil。钩子倒序，随后取间隔。非正参数返回 0。对正参数，设 k=max(attempt,0)。仅 base≤limit 右移 k 位时左移 base，否则取 limit，故 1≤d≤limit。d=1 单独返回，其他情况 h=⌊d/2⌋≥1，抖动在 [h,2h) 且不溢出。 |
| P07 重试释放与取消，`request.go` | 到达 closeRetryResponseBody 且体存在，则此次调用最终 Close 一次。声明长度在 [0,2048] 时先 CopyN 到 Discard，最多读取 2048 字节，其他长度直接关。间隔≤0 返回 ctx.Err，正间隔二选一且 defer 停表，同时就绪无优先级。只有等待成功才重置 dump 缓冲、已有 trace、响应切片、读取标志及结果。Err 保留规则见 X4。 |
| P08 URL 和头，`middleware.go`，`client.go`，`req.go` | 对不嵌套且替换后不产生新占位符的键，优先级为请求原样、请求转义、公共原样、公共转义。无左花括号则没有可匹配项。转义参数遇到唯一一对括号直接查表，复杂键沿用逐键字面替换。解析及补 scheme 后仍相对才拼 BaseURL。查询同键取请求值，既有查询保留为前缀。每次按键追加非空值列表，单键结果为旧前缀与追加前输入的拼接，见 X55、X56。公共头继承时克隆切片。公共 Cookie 和表单只在标记首次翻转时追加。 |
| P09 请求体，`client.go`，`middleware.go`，`request.go` | HEAD、OPTIONS 及禁用载荷的 GET 清除 marshalBody、Body、GetBody。其余优先级为 multipart、普通表单、有序表单、marshal。每个分支立即返回，奇数项在有序分支同步报错。SetBodyBytes 替换旧体的不可重放状态，每次工厂从偏移 0 开始。一次性文件的约束单独保存，普通体替换不能使它可重放。显式长度优先。 |
| P10 `RedirectPolicy`，`client.go`，`redirect.go` | 对 net/http 第 j≥1 次重定向检查，via 含 j 个既往请求，首轮 1，每跟随一次加 1。MaxRedirectPolicy(N) 仅放行 j<N，单独使用时最多跟随 max(0,N−1) 次，默认 N=10。NoRedirect 返回 ErrUseLastResponse。组合按顺序首错停止。SameHost 比较规范化主机，SameDomain 在至少三段时只去掉首段，均对比 via[0]。缺失才复制初始头，跨域删除策略在它之后执行才会删除刚复制的值。 |
| P11 `digestAuth`，`digest.go` | 对一次该包装器处理，第一次响应若未进入 401 挑战分支，二次发送数为 0。进入后处理原体、构造第二个请求，挑战解析或重放失败提前返回，成功仅再调用一次下层，第二次响应直接返回。故本层调用下层至多两次，不给嵌套重试总数作界。 |

## 响应、上传和下载

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P12 `Response → maxResponseBodyReader`，`request.go`，`client.go`，`response.go` | 有请求级上限则取它，否则取公共值。M≤0 或无体跳过。M>0 且非 HEAD 的已知长度>M 先关体、改 NoBody 并报错，余下包装。令 d 为累计返回字节数，n 为余额，初始 (0,M)。已有错误返回同错，空读不变。底层至多读 n+1，若读 b≤n 则转为 (d+b,n−b)，若超限则只交付 n 并锁存超限错误。恒有 d+n=M 且 d≤M。恰好 M 需再探读才能区分 EOF 与超长。限制发生在此读层，转换器仍可扩展输出。M1 检查边界。 |
| P13 `ToBytes → readResponseBody`，`response.go`，`client.go` | 按 Err、已读标记、无体、读取的顺序短路。实际读取分支 defer 关闭和缓存，读成功才执行转换器，读或转换失败保存 Err。缓存把“读过”和结果切片分开，因此转换器返回 (nil,nil) 也不会触发第二次读取。以独占响应、不重置为前提。重试或 SetBody(nil) 可清空标记。启用自动读取且非保存、状态>199、无错误才进入自动读取分支并恢复内存体。 |
| P14 结果分类，`response.go`，`middleware.go` | 默认检查器将 2xx 分为成功、≥400 分为错误、其余分为未知。parseResponseBody 在无底层响应或 204 时跳过解析。按状态选择目标，ToBytes 错误短路，自动解码使用转换后的 Content-Type。解码成功才保存结果及当时的分类，成功和错误对象至多取到一个。自定义检查器不受默认分割约束。无客户端时用默认分类及标准库解码器。 |
| P15 `SetFile → SetFileUpload → writeMultipartFormFile`，`request.go`，`middleware.go` | 每个上传描述仅在参数名、文件名和工厂齐全时追加，遍历一步至多追加一个。SetFile 探测句柄在 stat 失败或读取后关闭，真正发送重新打开。工厂成功即 defer Close，即使重试 Seek、首读或写部件出错也执行。成功时首读写恰好 size 字节，未见 EOF 再复制余部。外层 defer 关闭 multipart writer，仅在原错误为空时采用关闭错误。 |
| P16 `handleMultiPart → multipartBody`，`middleware.go` | 相同合法 boundary、相同字段、确定文件头与准确正文件长度时，计数和实际输出调用同一组字段、部件头及终止边界编码。每次给 payload 加 FileSize 前先验 FileSize≤MaxInt64−payload，最后同样检验编码开销。计数器自身可表示时，成功推断值等于实际长度。未知或合计过大用 −1，不预读内容。显式长度和强制分块另行处理。写端 CloseWithError 传递错误，不保证无人消费时能退出。 |
| P17 回调与输出，`middleware.go`，`client.go` | 正 n 使读写累计值增加 n。读取 EOF 且有未通知增量时补发，lastRead 随通知前进，重复零字节 EOF 不重发。写入恰达已知文件大小时越过节流。获取响应体后先注册清理，再创建目录和文件，创建失败仍执行 Close。空路径返回错误。写入已结束时才关闭实现 io.Closer 的输出，复制错误优先，否则返回关闭错误。 |
| P18 `ParallelDownload.Do → downloadSegment`，`parallel_download.go` | 设 HEAD 长度 L>0，段长 S>0。N=1+⌊(L−1)/S⌋。原子领取 0≤i<N 后才算 a=iS，故 a<L。长度 b=min(S,L−a)，区间 [a,a+b) 无缝且两两不交。每次最多写 b 字节，少一字节或探读仍有数据都失败。所有段完成后临时文件 [0,L) 恰覆盖一次。结论要求服务端按同一表示返回内容。缺少版本标识、未提供 Content-Range 或相同长度的错误字节无法由计数识别。 |
| P19 下载停止，`parallel_download.go` | 默认 5 个 worker，正配置最多启动 min(并发数,N) 个。任一失败用取消原因通知其余任务，所有 worker 均退出后才检查错误并决定是否打开目标。唯一临时文件由创建者关闭、移除，调用方 Writer 不关闭。目标复制即使足量也要返回写错，其后才检查短写和关闭错误。目标可能已有前缀。外部 I/O 不返回时没有终止保证。 |

## req 传输层、HTTP/1 与连接池

本节 `transport.go` 指根目录。区分三层计数，Request 的重试次数、连接池的拨号名额、协议内部的重发次数分别由不同的转移更新。

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P20 `RoundTrip → roundTrip`，`roundtrip.go`，`transport.go` | nil URL 提前报错并关体。HTTP(S) 先验头与尾。H2C、强制 HTTP/3 有独立入口。普通路径再验 scheme、方法、主机，失败关体。进入连接循环前选取一次代理，失败不复用旧连接。只有直连 HTTPS 且允许 HTTP/2 才走直接的协议缓存分支。隧道连接按目标和代理分池，重连要重新 CONNECT。创建取消上下文后，错误退出由 defer 取消，成功的替代协议路径主动取消该层，HTTP/1 则交给读循环管理。 |
| P21 `readTrackingBody → rewindBody`，`transport.go`，`http_request.go` | didRead、didClose 初始均假，对应调用只置真。未触及体可直接复用，否则需要时先关闭再用 GetBody 重取，缺工厂或工厂失败不能重放。除 HTTP/2 缓存未命中特例，新连接错误不重试。复用连接未写出时需无载荷或可重取，其他路径还检查可重放性与读服务器错误或空闲连接关闭。可重放判断涉及 GET、HEAD、OPTIONS、TRACE 或幂等键和体条件。 |
| P22 `wantConn.tryDeliver / cancel`，`transport.go` | 对一个等待者，最多一次成功交付。初态 done=false、容量 1 的结果通道为空。持同一把锁，交付者只有未完成才能写入并封闭，取消先到则置完成，后续交付失败。若交付先到而调用者改走取消，取消路径可取走未领取连接归还。等待者退出不蕴含独立拨号已停止。 |
| P23 `queueForDial → decConnsPerHost → closeLocked`，`transport.go` | 正上限 H 固定、按 key 配对取得和释放名额时，逻辑计数 c∈[0,H]。初值 0，直接拨号须 c<H 才加一，满则排队。释放须 c>0，有有效等待者则移交且 c 不变，否则减一。连接首个关闭错误成为标志，重复关闭不再减。该计数包含拨号中，不能当作闲置套接字数。 |
| P24 `tryPutIdleConn / queueForIdleConn / CloseIdleConnections`，`transport.go` | 每次合规归还的 HTTP/1 连接至多被一个等待者领走。idleMu 内要么成功直送立即返回，要么受每键容量约束入表，成功交付后从表移除。超总量从 LRU 淘汰。CloseIdleConnections 置换闲置表，再通知 HTTP/2、HTTP/3 各自的池。共享连接另行按流判断。 |
| P25 `persistConn.readLoop → bodyEOFSignal`，`transport.go` | 普通有体且不可写的 HTTP/1 响应，串行 Read/Close。closed 初假且只置真，首次非 nil 读错锁存，condfn 调过即清 fn。早关未见 EOF 则走 earlyCloseFn，向循环报告未完整读取。读循环只有收到完整 EOF 且 alive、未见连接 EOF、写请求完成等条件满足才尝试复用。无体分支可在交付前回池，升级连接单独处理。 |
| P26 消息边界，`http.go`，`transport.go` | 协议升级要求状态 101、Upgrade 非空且 Connection 含 Upgrade。普通 1xx 计数到第 6 个报错。交给 http.ReadResponse 解析状态、长度、分块和 Trailer。假定标准库按声明长度限制固定长度体，提前 EOF 转 UnexpectedEOF。HEAD、1xx、204、304 的无体判定由标准库提供。两种长度标记并存时连接策略见 X21。 |
| P27 `internal/chunked.go` | 底层 httputil.NewChunkedWriter 编码，只有目标为 bufio.Writer 且 n>0、无写错误时额外 Flush 并返回其错误。空写不会自行终止消息。Close 写零块行，最终空行由调用方写入。标准库编解码视为外部契约，往返及刷新由本地测试核对。 |
| P28 原始头捕获，`transport.go`，`header.go` | 开启原始响应头 dump 时，已缓冲字节及其后读入字节构成连续前缀。解析结束时减去 br.Buffered() 即已消费长度，故正文和下一响应不会提前写入本次头。前提是所有补读都经过 persistConn.Read。普通字段用 Header.WriteSubset。追踪及排序路径过滤排除项，清理换行和首尾空白时先复制切片，首次写错即停。 |
| P29 JS 构建，`roundtrip_js.go` | js/wasm 下有自定义拨号器、缺 Fetch 或 Node.js 默认环境时走普通 roundTrip。其他环境转交零值 http.Transport。在 Node 模拟浏览器全局对象，验证拨号回退及 0、1、257、65537 字节四组 Fetch 请求，未覆盖浏览器网络栈。 |

### Alt-Svc、回退与地址

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P30 `internal/netutil/addr.go`，`internal/altsvcutil/altsvcutil.go` | 对普通 HTTP(S) 主机，显式端口优先，缺省按 scheme 取 80 或 443，JoinHostPort 负责 IPv6 方括号。ParseHeader 按项累加，出错不能把已有前缀视作完整成功。ConvertURL 在 URL 值副本上组合替代主机和端口，故原 URL 的路径与查询保持。 |
| P31 `pkg/altsvc.AltSvcJar`，`pkg/altsvc/altsvc.go`，`transport.go` | jar 的读、过期删除和写均持同一锁，不外改返回指针。挂起表及冷却表持 pendingAltSvcsMu。先登记对象再异步拨号，结果提交前比对对象身份。领取候选项时先清空 entries，同一批至多一个试用者。只把成功项晋升。过期、冷却与失败另走清理。并发普通请求下成立，配置须在并发使用前固定。 |
| P32 `HTTP/3 fallback`，`transport.go`，`http3_settings.go` | 在允许回退的 HTTPS 失败路径，取消或截止错误被守卫排除，重放失败则不能向下重发。成功重放后使用禁用 HTTP/3 的分支，替代地址路径恢复原请求 URL，故此回退边不能立即自环。设定额外 SETTINGS 时把键值逐项复制到新 map，已有 t3 再取副本，调用者后改原表不影响这两份。 |

## HTTP/2

除公开参数外，本节相对 `internal/http2/`。

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P33 `clientConnPool`，`client_conn_pool.go` | 对所有键 k 和连接 c，完整加删操作后 `count(conns[k],c)=count(keys[c],k)∈{0,1}`。空表为 0。持锁 addConnLocked 遇已有边直接返回，否则双向各追加一次。MarkDead 以旧反向表列出且仅列出相邻键，各移除该 c，再删反向项。非邻接边不变。锁使并发临界区可按上述顺序归纳。M2 独立对照。 |
| P34 `GetClientConn → dialCall`，`client_conn_pool.go` | 普通可拨号分支每键同时最多有一个登记中的 dialCall。锁内先查现项，命中复用，未命中才新建并登记。完成后移除，结果写入先于 done 关闭，等待接收后可见。仅缓存未命中与单次专用连接另行返回或拨号。不同上下文复用已取消拨号有重新选择分支，不能从单次登记推出终生只拨一次。 等待者可按自己的上下文返回，追踪回调在释放池锁后执行。 |
| P35 `Transport.RoundTripOpt`，`transport.go` | 对单次该循环，第一次 retry=0，每次回边加一，只有 retry≤6 且错误可重试、请求可重建才回边，故最多 8 次 cc.RoundTrip。缓存限制、等待时取消或重建失败可提前结束。未开流即失去槽位且外层可接管或可原体重试时，保留未读的请求体。其余失败分支负责关闭，工厂失败不得以旧体重试。上界不包含取连接函数内部重选。 |
| P36 `ClientConn → clientStream`，`transport.go` | 初值超出 31 位回到 1，其余置最低位。优先级帧只能抬高初值至范围内奇数。预留时给已排队请求留足编号，判定 next+2×queued≤2³¹−1。依次取 next、增 2，发出最后一个合法编号或单次连接发出首流后禁用复用。每个经池预留的请求在开流前或清理时二选一递减，reservationReleased 排除重复释放。GOAWAY 阻止新预留。 |
| P37 流中止，`transport.go` | abortOnce 初未执行，首次中止登记错误、关闭 abort 并唤醒等待，后续不重关。除 P35 中保留的体外，请求体关闭用锁内 reqBodyClosed 标记协调，已有关闭任务时清理等待其完成，再结束流。若此时上下文取消，返回前仍等已发布的关闭任务。标记先于异步关闭发布，故中止可见不等于体已关完。 |
| P38 `inflow / outflow`，`flow.go`，`transport.go` | 定义入站信用 C=avail+unsent。两个不同窗口同时足够才各扣帧长，否则都不动。退还 x 后无论暂存还是合并发更新，C 均增加 x，因为转移只将 unsent 搬至 avail。故 C=初值−累计成功取用+累计退还。正常 DATA 立即退填充，写管道失败另退连接数据额。出站有父窗口时可取量为二者最小值，合规取用同步扣两者。限合法 31 位窗口和成功更新，未证全局收支平衡。 上传缓冲上限为 min(帧限,512 KiB)，已知体长小于上限时才加一探读。 |
| P39 `dataBuffer → pipe → transportResponseBody`，`databuffer.go`，`pipe.go`，`transport.go` | 空缓冲 size=0，尾写 n 增 n，头读 b 减 b，整块耗尽才退池，故未读量等于写入减读出。pipe 锁内先查强制中断，再取缓冲，再查正常关闭，最后等待。Done 只关一次。已知长度体在超出时截断并锁存错误，提前 EOF 且剩余正时报 UnexpectedEOF。Close 断管、终止流、按未读量退连接窗口，获取写锁可能等待。见 X9。 |
| P40 `golang.org/x/net/http2.Framer` 和公开参数，`transport.go`，根 `http2/priority.go`、`http2/setting.go` | 初始设置先经 wire.Setting.Valid 检查，再用其值配置每条连接的入站表、窗、帧和头限制，不改共享 Transport。发送流量窗口与帧上限由对端设置决定。对端有上限时，编码前先按字段成本累加检查，避免拒绝时改变 HPACK 状态。分片首帧 HEADERS，后续同号 CONTINUATION，最后一个标记 END_HEADERS。帧解析交由 x/net/http2。 |

## HTTP/3 与 qlog

本节相对 `internal/http3/`，只推导本库处理的 HTTP/3 事件和调用次序。

| 编号、类型和位置 | 命题与推导 |
|---|---|
| P41 `RoundTripOpt → getClient → reserveClient`，`transport.go` | Once 最多初始化一次。锁内按地址找到或登记当前项，缓存未命中不会创建 QUIC 连接。每次预留先加一，取消或拨号失败直接释放，成功者在 AddConn 或 roundTrip 返回后释放。旧拨号失败只可删除仍指向自身的条目。空闲关闭另查活动流。禁用后的池不再接单，最后一条读写均结束的流触发关闭。等待拨号及关闭底层连接发生在池锁外。 |
| P42 `doRoundTripOpt`，`transport.go` | 子调用的 isRetried 只能 false→true，true 出错直接返回，故每个入口至多两次 clientConn.RoundTrip。观察到取消时不重发。未开流时可复用原请求。其他错误只有 RequestRejected 且无体或 GetBody 成功才越过守卫，后者复制请求再换体。工厂出错终止，重建后仅查缓存仍未命中时释放新体。 |
| P43 `ClientConn`，`client.go` | GET/HEAD 的 0-RTT 方法在副本上改写，普通请求等待握手。发送协程捕获原体、长度和 dump，OnceFunc 只关闭原体一次。已知长度 L 时最多发送 L 字节，再探读最多一个字节，短体或多余内容导致上传报错。服务端可在上传结束前返回，调用方可能先收到响应。第六个非 101 信息响应取消读写并报错。 |
| P44 控制流，`conn.go` | 控制、QPACK 编码、解码三种单向流各有一次性原子标记，只有一次 CAS 能成功。控制流首个被处理的帧须为 SETTINGS，先写设置再关通知通道，接收后可见。保留帧由解析器关闭连接，控制流收到该错误直接退出。数据报能力还需后续检查。接受的 GOAWAY 请求流号可被 4 整除且不递增，首个给上界，以后更大即拒绝。开流前按预期号预检，分配后持锁按实际 ID 复检。达到界限则取消，未达到才登记，下一个预期号取已有值和实际 ID 加四的较大者。 |
| P45 `stateTrackingStream`，`state_tracking_stream.go` | 对非 nil 终止原因，用 (S,R) 表示 sendErr、recvErr 是否非空，初态 (0,0)。mx 内本位已置则不变，首次置位且对位为 1 才调用 clearStream。因此两侧都终止后恰调用一次，与先后无关。读写 deadline 错误不置位。队列从空开始，未关接收且长度<32 才尾插，接收先弹队首再看错误，故长度≤32，已接纳项按 FIFO 出队，不承诺无丢弃。 |
| P46 数据报和编号，`conn.go`，`ip_addr.go` | 数据报使用四分之一流号。接收值 q 先验 0≤q≤2⁶⁰−1，乘 4 后小于 2⁶²，低两位为零，再除 4 得原值。流表不存在对应项就跳过。非空 IP 列表按策略取首个匹配地址，无匹配退回首项。 |
| P47 `requestWriter / updateResponseFromHeaders`，`request_writer.go`，`headers.go` | 请求编码共享缓冲持 mutex，退出先重置缓冲和关闭编码器再解锁。外部写入使用私有副本，足量且无错才通知 WroteHeaders。响应头和尾部均先限制编码帧长度，解码预算每字段扣 name、value 字节数加 32，余额负即拒绝。响应先有且只有一个三位 :status，范围 100..999，普通头后不再允许伪头。初始头的重复 Content-Length 须相同且可解析为非负 int64。尾部拒绝伪头、大写或非法字段名、非法值和代码列明的连接级字段。没有逐项检查所有字段的尾部语义。 |
| P48 `RequestStream → Stream → responseBody`，`frames.go`，`stream.go`，`body.go` | 正常发送后 sentRequest 阻止重发请求头。数据读取受帧余量及已知正文长度 L 限制。每步扣实际 n，累计交付≤L。跳过扩展帧时只计帧头字节，跳完才清零。截断帧、尾部字段或定长体的提前 EOF 转为 UnexpectedEOF。空 DATA 跳过，已达上限仍有数据则取消。reqDone 非空时首次 Read 错误或 Close 经 Once 关闭。无编码的普通响应即使启用自动解压也交付原始体。 |
| P49 `parseSettingsFrame`，`frames.go` | 长度>8192 拒绝，否则先 ReadFull，截短不成功。令 D 为已读键集，初始空，三个专用键由各自布尔位表示，其他键由 Other 的成员关系表示。每步必须读完两个 varint，命中 D 立即失败，8 与 51 还要求值为 0 或 1。成功步恰增加一个键，剩余字节严格减少，故成功恰消费声明载荷、键唯一、标志合法。仅成功出口在非 nil recorder 上调用一次 RecordEvent。M3 覆盖有限子域。 |
| P50 SETTINGS 写入，`frames.go`，`client.go`，`transport.go` | 拨号前及控制流建立前检查 62 位范围、专用键重复和开关值。对通过检查的固定设置，payloadLen 从 0 累加每个实际发出键值的 varint 长度。Append 与之使用相同谓词，遍历顺序不影响和，故声明长度等于实际载荷长度。专用开关 false 时省略，接收端显式 0 经重编码可能消失。FrameCreated 早于外层写成功，不能据事件推断已送达。 |
| P51 `qlogRecorder`，`conn.go`，`qlog.go` | nil trace、旧接口明确拒绝 schema 或 AddProducer 返回 nil 时无 recorder。否则以非空 rec 开始，AfterFunc 登记 Close。以写锁内置 nil 为关闭点。RecordEvent 从检查直到下层调用结束持读锁，写锁必等此前转发结束。关闭点后新读看见 nil，所有 Close 中仅第一次能取到非空值并在锁外调用下层 Close，即使它报错也不会重试。并发读可重叠，要求下层支持并发且不回调关闭。取消发生不等于 AfterFunc 已运行，第二个 Close 返回也不代表底层 Close 已完成。 |
| P52 qlog 数据快照，`qlog.go`、`frames.go` | 目标为新建零值 SettingsFrame。v0.67.0 的标志缺席写 −1，开启写 1，关闭保留 0。v0.64.1 缺席保持 nil，在场赋指向布尔值的指针。两个版本均经 M3 对照。Other 由 maps.Clone 复制，每组头字段构造独立事件切片，编码缓冲复用不影响已建事件。接收帧总长度为实际帧头宽度加声明载荷长度，超出本机 int 时省略。声明长度不能证明载荷完整到达。 |
| P53 错误及 trace，`error.go`，`trace.go` | nil 原样返回，识别到流或应用错误时复制 Remote 和码，其他错误原样。Error 与错误码沿用 quic-go/http3 类型。追踪回调有 nil 守卫，fakeConn 的地址查询转发，其读写、关闭和 deadline 操作均 panic，不能作实际连接使用。 |

## 其余包与跨包边界

| 编号、包和位置 | 命题与推导 |
|---|---|
| P54 `req`，`client_impersonate_profile.go`，`client_impersonate.go` | 经 setBrowserProfile 切换时，先清理其管理的 HTTP/2 初始流号、优先级及 HTTP/3 设置，再逐键删除旧公共头并装入新基础头，按请求类别补缺省头。因此重置点后旧值不由这些槽继承，已建连接不在该转移内。 |
| P55 `req`，`client.go`，`transport.go`，`dns.go` | SetHosts 在安装拨号器时建有效表与无效表。拆地址失败即退，IP 字面量直拨，普通键先查无效表，再查有效表，缺失报 DNSError，命中用原端口。该模式在普通连接选择时拒绝代理。DNS-over-TLS 拨号器克隆地址列表，逐项尝试到首次 TCP 成功或返回最后错误，返回 TLS 包装不证明握手完成。 |
| P56 `internal/socks`，`socks.go`，`client.go` | 自行拨号与借用连接区分所有权。前者在连接建立后若 SOCKS 协商失败则关闭，成功才交给调用者，后者直接返回协商结果。上下文到期通过 deadline 或取消监听影响阻塞 I/O，依赖底层实现 deadline。 |
| P57 `pkg/tls`，`conn.go`，根 `tls_utls.go`、`tls_fingerprint.go`、`tls_info.go`、`transport.go`、`internal/transport/tls.go` | Conn 是接口。绑定的握手闭包每次从本 Transport 克隆配置，固定 ID 的 Seed、Weights 在克隆函数内复制所指值。ParseTLSClientHello 先复制原字节，每次工厂再复制一次，故各次解析不共享输入存储。TLSInfo 对无响应、无 TLS 或无对端证书返回 nil，其他情况取首证书。强制 HTTP/1 的内建预设不提议 h2，标准 HTTPS 代理首跳保留 HTTP/1 CONNECT。标准和延迟握手调用跟踪钩子。异步握手结果经无缓冲通道交付，成功发送后由接收方处理，未送达的迟到连接由发送方关闭。未证明外部钩子终止。 |
| P58 `internal/ascii`、`internal/header`，`print.go`，`header.go`，`sort.go` | ASCII 折叠比较先核长度，逐字节验证相同或折叠后相同，首个不等提前假，遍历完才真。排序 Swap 仅交换键值对，故排序前后多重集相同。顺序表重复键的最后一次赋值决定显式排名，不能由此推出所有未列键的稳定顺序。 |
| P59 `internal/compress/reader.go`、`internal/charsets/charsets.go`，根 `decode.go` | gzip、raw deflate、br、zstd 首读初始化，失败锁存。一个读者可与 Close 交叠。关闭者先标记关闭并关底层，读者在场时由读者退出清理解码器，否则关闭者清理。BOM 优先，HTML 声明必须有字面 <m 或 <M 以及等号，否则跳过 tokenizer。首读之后的分片检测最多保留 512 字节 ASCII 前缀，首个样本和后续字节共用同一解码器。任意位置声明不在保证内。 |
| P60 `internal/dump` 与根 `dump.go`、`internal/dump/dump.go`，`transport.go` | 输出优先取具体部位，再取方向，最后全局 Writer。异步队列容量 20，入队前复制，队列非空时已有 worker。持锁从空闲转运行才启动一个 worker，取空后在同一锁下退出。Stop 拒绝后续异步入队，唤醒等待者并等在途写入结束。克隆共享写锁。保证仅涵盖返回的 Writer 调用，不保证写入成功或回调可重入。 |
| P61 `req`，`trace.go`，`request.go`，`response.go`，`logger.go` | update 和 snapshot 持同一锁，快照取自一次完整更新之后或初态。无追踪返回零 TraceInfo，endTime 缺失时用返回时刻。TotalTime 优先取追踪耗时，无追踪时优先用 receivedAt。选定的起止时间缺失或倒序则计零。禁用 logger 的三种输出均为空函数。 |
| P62 `internal/header/request.go` | 三个协议共用 ContentLength 和字段校验。nil 或 http.NoBody 对应 0，其余零声明映射到 −1。HTTP/2、HTTP/3 在修改编码状态前检查主机，空方法用 GET，普通 CONNECT 省略路径。按组缓冲有序字段，Flush 后清零。HTTP/2 的 Cookie 在同一排序位置按分号拆开，HTTP/3 保留原值。显式空 User-Agent 抑制默认值。 |
| P63 `internal/common`、`internal/util`、`internal/tests`、`internal/testcert`，`error.go`，`util.go`，`reader.go`，`condition.go`，`file.go`，`testcert.go` | 公共取消错误由单一包变量构造。类型辅助函数按字符串包含关系识别 JSON/XML，不能据此证明内容有效。测试路径函数只拼接根目录与文件名，WaitCondition 仅在一次谓词为真时返回真，轮询结束返回假。测试证书辅助函数只替换指定文本标记。 |

## 示例和独立模块

路径相对 `examples/`，另标出的文档示例属于根模块。下表量化于单次指定调用，不依赖外部站点。

| 编号、包与位置 | 命题与推导 |
|---|---|
| P64 根 `docs/examples/basic_test.go` | fetchUser 先检查请求错误，再拒绝非成功状态，只有两关均通过才交付结果。TestBasic 的本地服务只验证 42 和 expand=profile 这一例。 |
| P65 `find-popular-repo/main.go` | 在每页至多 100 个有效仓库且星数非负的固定列表上，从第 1 页开始遍历全部项。若当前星数≥历史最大值则替换，故保持前缀最大值且并列取最后一项。首个短页终止。N 个结果需要 ⌊N/100⌋+1 次请求，整百时最后一页为空。无结果返回空名和 0。 |
| P66 `opentelemetry-jaeger-tracing/main.go`，子包 `github/github.go` | 同 P65 的分页前提。初始 nil，逐页从第 0 项开始遍历，首个有效项目成为候选，随后比较 ≥，保持前缀最大值。请求出错即返回，所有页为空时报错。创建 span 后 defer End，正常和错误出口都会执行。 |
| P67 `upload/uploadclient/main.go`，`upload/uploadserver/main.go` | 客户端配置同名 files 的两个文件与两个字段。服务端解析失败或首次保存失败即 400，先前保存不回滚。成功前缀长度 k 每保存一次增一，全成功才报告数量和 200。客户端未检查完整结果。 |
| P68 `uploadcallback/uploadclient/main.go`，`uploadcallback/uploadserver/main.go` | SlowReader 的游标 n 从 0 开始。对 0≤n≤size，先求 size−n，再取它和缓冲长度的较小者 k，故 0≤n+k≤size，连 size=MaxInt 也不溢出。每步给出 k 个 h，耗尽后读 EOF，Close 无副作用，工厂重新起算。服务端 Copy 到 Discard 出错返回 400，复制成功才返回 200。 |

## M · 有限模型与盲区

以下四个模型直接调用生产实现，用独立状态对照。它们随普通 `go test` 运行，无需构建标签。四项共 12,713 条枚举输入或轨迹，单独列出的边界样例不计入。

| 模型和测试位置 | 枚举域、判据、实测 | 模型外 |
|---|---|---|
| M1 `state_invariant_test.go` | 数据为 abcd 长度 0..4 的前缀，M=1..3。每条轨迹含四个大小 0..3 的读操作，四进制穷举 5×3×4⁴=3840 条，共 15360 步。参考状态为源位置与终止错误，按可见前缀裁剪，逐步核对返回字节、errors.Is 与余额，全通过。 | 仅 strings.Reader，未枚举正 n 同时报错、阻塞、无限流及并发关闭。 |
| M2 `internal/http2/protocol_invariant_test.go` | 两键、两连接，4 个加边和 2 个删连接操作，六进制穷举 6⁵=7776 条，共 38880 步。参考状态为 2×2 布尔矩阵，逐步核对双向成员与行列长度，均相等。 | 只执行串行临界区操作，未覆盖拨号、关闭、等待和预留调度。 |
| M3 `internal/http3/protocol_invariant_test.go` | 单字节键值对集合为 {8,51}×{0,1,2} 加 (6,0)、(33,0)，长度 0..3。共 1+8+64+512=585 个载荷。按前缀扫描重复键与标志范围独立判定。105 个接受、480 个拒绝，接受项的 qlog 两标志均与对应版本的缺席、关闭、开启参考值一致。 | 未检查完整事件数量、其他字段、多字节 varint、截断、流分片或真实 QUIC。 |
| M4 `internal/http3/protocol_invariant_test.go` | SETTINGS 后插入一个扩展帧，两个 GOAWAY 编号各取 0..15。空闲和有在途流两种状态共 2×16²=512 条。检查设置通知、首个关闭码与最后接受的上限。另测空流、缺少或重复设置、截断、长度不符。 | 同步驱动控制流解析器，未模拟网络调度和数据报协商。 |

## X · 已重放的反例

X1–X16 的行号和“实际”列指向 `0d788a9` 的实现。X8、X9、X11 直接构造内部状态。X7 使用有意违反配对要求的输入。当前 `TestReqStateInvariant`、`TestPoolInvariant`、`TestProtocolInvariant` 等断言修复后的结果，X4、X9 仍检验原有优先级。X14 由 `pkg/altsvc` 的竞态测试覆盖。 X17 起也包含审查和重构过程中发现的情况，未将每项都归因到同一历史版本。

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
| X14 `pkg/altsvc/altsvc.go:29,51` | 新 jar，同键并发一次 Get 和一次 Set，测试见下。 | 期望读写有同步顺序。写端锁没有覆盖读端，启动与 Wait 之间两访问互无 happens-before。实测 race 报告命中上述两行。 |
| X15 `examples/find-popular-repo/main.go:56–98` | 页一 100 个不同仓库均 0 星，页二仅 best 有 1 星。 | 期望最大值 1。实际只请求 1 页，返回 0 星且无错。停止检查取了 len(repo)。 |
| X16 `examples/opentelemetry-jaeger-tracing/main.go:87–117` | 同 X15，第二页最高项位于下标 0。 | 期望最大值 1。实际请求 2 页却返回 0 星且无错。首项只用于首次初始化，每页循环都从下标 1 开始。 |
| X17 `internal/http3/transport.go` | 地址 A 的旧连接失败前，池中 A 已指向新连接。 | 按键无条件删除会误删替代者。删除前比对对象身份。 |
| X18 `middleware.go` | 声明文件长 MaxInt64，再加任一正 multipart 头长。 | 算术回绕产生非法负值，现改用未知长度 −1。 |
| X19 `internal/http2/transport.go` | next=2³¹−1，无预留。另取单次连接，首流已分配。 | 严格小于会放弃最后一号，单次连接也可能重复预留。分别检查编号及一次性。 |
| X20 同上 | 声明长度 MaxInt64，帧限 16 KiB。 | 先加一回绕，缓冲缩为 1 字节。先比较再加一。 |
| X21 `transport.go` | 读一个同时声明 chunked 与长度的 HTTP/1.1 响应。 | “一定置 Close”被基线及本地两版标准库反驳。按分块读取，移除长度，未由此强制关闭。历史分支 `f096559` 的策略未进入本基线。 |
| X22 `internal/http3/client.go` | 取请求关闭函数后，调用方更换 Body，再让上传协程执行清理。 | 读取可变请求会关错对象。现捕获原 Body，并用 OnceFunc 关闭一次。 |
| X23 `internal/http3/transport.go` | 禁用时尚有在读的流，随后读完并关闭。 | 仅扫描一次闲置连接会遗漏晚完成者。池停止接单，最后一条流退出后关闭。 |
| X24 `digest.go` | 挑战字段间含制表符，带引号的 qop 列表含空白。 | 按字面逗号或空格切分可能错过 auth。分隔空白与引号内数据分别处理。 |
| X25 `internal/header/request.go` | 空方法、无体 POST 分别经 HTTP/2 与 HTTP/3 编码。 | 两路径的默认方法或 0 长度字段曾不一致。现在共用伪头及字段生成逻辑。 |
| X26 `internal/http3/headers.go` | 尾部压缩长度在限制内，逐字段加 32 后超过预算。 | 原路径可接受超额尾部。现与初始头共用预算检查，见 TestH3Trailers。 |
| X27 `internal/http3/client.go` | 上传声明短于实际数据，剩余 8193 字节。 | 发完声明长度后仍可读完整个剩余输入。TestH3UploadLength 检查最多再消费一字节。 |
| X28 `internal/http2/transport.go` | GotConn 后、分配流之前关闭连接，无重建工厂，体长 1、17、513。 | 旧清理先关闭原体，重试再次关闭。TestHistoricalH2ReservationLoss 核对未消费字节数、关闭次数及预留数。 |
| X29 `tls_utls.go` | 预设握手，强制 HTTP/1，对端支持两种协议。 | 协商 h2 后交给 HTTP/1 解析器失败。TestHistoricalTLSConfig 核对协商和实际响应协议。 |
| X30 `internal/http3/conn.go` | 并发开流，预测号小于 GOAWAY，实际分配号跨过界限。 | 只预检会接收超界流。TestHistoricalH3 覆盖实号复检和乱序。 |
| X31 `transport.go` | 强制 HTTP/2，同一目标分别直连和经代理。 | 旧分支先选直连，未经过指定隧道。TestHistoricalProxyTLS 按来源端口、CONNECT 次数和选路错误核对隔离及复用。 |
| X32 同上 | HTTPS 代理首跳同时支持 h2 与 HTTP/1.1。 | 协商 h2 后发送 HTTP/1 CONNECT 失败。TestHistoricalProxyTLS 验证首跳和隧道内的协议可不同。 |
| X33 `response.go` | 转换器返回 (nil,nil)，连续读取两次。 | 以切片非空表示已读会重复转换和关闭。TestHistoricalResponse 检查调用次数。 |
| X34 `middleware.go` | 传入空文件名，或输出的 Close 单独报错。 | 可触发 panic 或丢失错误。TestHistoricalDownload 检查错误和资源释放。 |
| X35 `examples/uploadcallback/uploadserver` | 正文交付 0、1 或 32769 字节后返回读取错误。 | 旧服务仍返回 200。TestUploadCompletion 区分完整和中断上传。 |
| X36 `examples/uploadcallback/uploadclient` | size=MaxInt，剩 11 字节，缓冲为 16 或 513。 | 先做 n+len 回绕为负。TestSlowReaderBounds 与 32、64 位整数模型覆盖末段。 |
| X37 `internal/http2/transport.go` | 标准及延迟 TLS 握手，信任本地证书根。 | 部分路径的开始和结束跟踪均为 0，或遗漏证书链。TestHistoricalTLSConfig 检查两次通知及验证结果，TestHistoricalTLSDeadline 覆盖握手超时。 |
| X38 `internal/http2/transport.go` | 连接先中止，请求体的 Close 阻塞，此时取消上下文。正文为 0、1、513 字节。 | 过去可在 Close 完成前返回。TestHistoricalH2AbortClose 等待关闭任务结束再取结果。 |
| X39 `parallel_download.go` | 输出 Writer 在末次写入同时返回完整长度和 io.ErrClosedPipe，并发度分别取 1、2、4、7。 | 原先 CopyN 吞掉末次写错。TestHistoricalParallel 要求足量时仍返回原错误。 |
| X40 `request.go` | 重试响应声明长度 1，实际 65536 字节。 | 原先清理会读完。TestHistoricalRetry 检查实际读取量至多 2048 字节。 |
| X41 `internal/http3/frames.go` | ID 或值为 2⁶²、MaxUint64，额外键 6 重复或开关为 2。 | 过去进入拨号，超出整数范围时无法编码。TestH3SettingBounds 核对拒绝位置及合法边界。 |
| X42 `response.go` | 手工构造状态 200 的 Response，Request 为空或没有 client。 | 读取、分类和解码曾解引用空指针。TestHistoricalResponse 验证正文、解码、空元数据和零值响应。 |
| X43 `internal/util/util.go` | Into(nil)、设置类型为 `**T` 的 nil 指针、用类型为 `*T` 的 nil 指针配置公共错误。 | 曾在反射时 panic。TestHistoricalResult 要求无目标时报错，带类型的空指针产生独立目标。仅讨论值、一、二级指针。 |
| X44 `header.go` | X-List 的多个值带首尾空白，分别打开或关闭排序、追踪。 | 写出前的清理曾覆盖输入切片。TestHistoricalHeaders 核对输入原样保留，追踪和报文使用清理后的值。 |
| X45 `transport.go` | 指定头顺序，Writer 只在 X-List 处返回 io.ErrClosedPipe。 | 过去忽略该错误并继续发送。TestHistoricalHeaders 检查四种模式均返回写错。 |
| X46 `req.go` | 查询或表单有键 x，值是 nil 或非 nil 的空切片。 | 逐值 Add 的克隆会漏键。TestHistoricalClone 同时检查存在性、nil 和元素。 |
| X47 `internal/util/util.go` | 类型字符串为 application/json+xml。 | 两个子串谓词都为真，不能假定互斥。TestHistoricalResponse 检查既有的 JSON 优先级。 |
| X48 `examples/upload/uploadserver` | 临时目录内先成功保存一个文件，第二个目标是目录。 | 返回 400 且第一个文件仍存在。TestUploadPrefix 验证成功前缀，不承诺成批回滚。 |
| X49 `internal/http3/frames.go`、`stream.go` | DATA 只有类型字节、扩展帧不完整，或尾部 HEADERS 声明 2 字节却无载荷。 | io.ReadAll 曾返回成功。TestH3ResponseLengths 检查三种完整帧的每个非空真前缀均报 UnexpectedEOF，还检查 0、1、128 个空 DATA 后首个有效字节。 |
| X50 `response.go` | DNS 起点和返回时刻已知，StartTime 为空。 | 本轮中间版本提前返回零。TestHistoricalTrace 确认仍用 DNS 起点，并覆盖无追踪时的倒序时钟。 |
| X51 `middleware.go` | 禁用预读，正文转换器将 JSON 响应改成 XML。 | 本轮中间版本按旧响应头解码。TestHistoricalResult 交叉验证 200、400 和预读开关，转换器只执行一次。 |
| X52 `internal/http3/frames.go`、`qlog.go` | 扩展帧为 `21 02 08 01`，或长度字段用双字节表示。 | 过去仅计帧头，首例总长记为 2。TestHistoricalQlog 核对七类帧、两种表示和 32 位溢出，TestH3Trailers 检查尾部字段。 |
| X53 `internal/http3/conn.go` | 控制流首帧为保留类型 2、6、8、9，载荷为空。 | 曾先后请求以不同错误码关闭连接。M4 断言关闭回调仅一次，错误为 H3_FRAME_UNEXPECTED。 |
| X54 `internal/http3/request_writer.go` | Writer 返回应写长度减一和 nil。 | 旧实现报告成功。TestHistoricalH3RequestFields 检查返回 io.ErrShortWrite 且不通知 WroteHeaders，并对照随后成功写出的字段与 qlog 快照。 |
| X55 `req.go`，`request.go` | 数组为 a、b、c、d。令查询键的原值为前 1 项，追加同一数组的前 3 项。 | 旧代码逐项追加，未读的 b、c 被覆盖，得到四个 a。整段 append 得到 a、a、b、c。TestHistoricalURL 对照 196 种组合。 |
| X56 `req.go` | 直接把同一数组的 `buf[:1]`、`buf[1:]` 赋给公开 FormData 字段里的两个键，再给首键追加一个值。 | 后一个键的首项也会改变。跨键隔离要求目标切片的可写余量不覆盖其他键或未读输入。通过 SetCommonFormDataFromValues 从空表传入这两个切片时各键独立复制，TestHistoricalURL 覆盖该路径。 |

## 复核

在根目录执行以下命令。第三条用 Python 和 `z3-solver` 独立重放模型，Go 构建和测试不依赖 Python。脚本中 `old` 表示修复前的转移，`intermediate` 表示本轮曾引入并已修正的回归，`current` 表示现有行为。遇到未知结果、空前提、重复标签、整组缺失或预期外判定，脚本以非零状态退出。

68 组每组至少有一个形式化子命题，共有 100 个证明检查和 38 个反例检查。反例检查按模型计数，例如 X36 的两种整数宽度分别计数。表中其他反例由 Go 测试重放。X4、X9、X21、X47、X48、X56 描述当前行为的限制。

```sh
go test -race -count=1 ./... ./internal/testdata
go test -run '^Test(ReqStateInvariant|PoolInvariant|ProtocolInvariant)$' . ./internal/http2 ./internal/http3
python docs/prove_invariants.py
(cd examples/find-popular-repo && go test ./...)
(cd examples/opentelemetry-jaeger-tracing && go test ./...)
(cd examples/upload/uploadclient && go test ./...)
(cd examples/upload/uploadserver && go test ./...)
(cd examples/uploadcallback/uploadclient && go test ./...)
(cd examples/uploadcallback/uploadserver && go test ./...)
```

## U · 尚未建立的保证

- **U1** 没有推导整个程序的活性。自定义 Reader、Writer、Dial、回调或服务器不返回时，取消不保证所有等待立即完成。竞态检测仅覆盖实际执行的交错。
- **U2** 客户端配置及自定义引用由调用方管理。测试隔离可变容器，并未证明更改正在使用的配置、闭包环境或外部 Writer 可以并发执行。
- **U3** `internal/testdata` 需显式运行。测试固定证书有效期内的时间，用本地 TLS 服务验证夹具。真实公网、完整浏览器、所有操作系统和依赖内部状态都超出这里的模型。
- **U4** 文件长度、范围、ETag 及分片内容须由服务端如实提供。输出写入失败没有通用回滚机制。需要原子替换时，调用方仍需用同一文件系统的临时目标并在成功后重命名。
