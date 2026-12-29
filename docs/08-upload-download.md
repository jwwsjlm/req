# 上传与下载

## 文件路径、内存和 Reader 上传

```go
resp, err := client.R().
	SetFile("file", "./report.pdf").
	Post(uploadURL)
```

内存内容：

```go
resp, err := client.R().
	SetFileBytes("file", "note.txt", []byte("hello")).
	Post(uploadURL)
```

Reader：

```go
resp, err := client.R().
	SetFileReader("file", "note.txt", strings.NewReader("hello")).
	Post(uploadURL)
```

需要显式 part Content-Type 时使用 `SetMultipartField(paramName, filename, contentType, reader)`。

## 完全自定义 FileUpload

```go
upload := req.FileUpload{
	ParamName:   "file",
	FileName:    "report.bin",
	FileSize:    size,
	ContentType: "application/octet-stream",
	GetFileContent: func() (io.ReadCloser, error) {
		return os.Open(path)
	},
}

resp, err := client.R().SetFileUpload(upload).Post(uploadURL)
```

`GetFileContent` 每次调用都应返回从头开始的新 reader。需要重试时使用这个工厂、`SetFile` 或 `SetFileBytes`。`SetFileReader` 和 `SetMultipartField` 只持有一次性的 reader，开启重试时请求会提前报错。

没有手工指定长度时，只有所有文件的 `FileSize` 均为正、`ContentType` 均已知且未强制分块，才会预计算整个 multipart 的 `Content-Length`。计算包含表单字段、文件头、边界和结束符，无需把文件装进内存。零长度、未知大小或总长溢出均按未知长度发送。

## 表单字段和多个文件

```go
resp, err := client.R().
	SetFormData(map[string]string{"kind": "invoice"}).
	SetFiles(map[string]string{
		"front": "./front.png",
		"back":  "./back.png",
	}).
	Post(uploadURL)
```

## 上传进度

```go
resp, err := client.R().
	SetUploadCallback(func(info req.UploadInfo) {
		log.Printf("%s: %d/%d", info.FileName, info.UploadedSize, info.FileSize)
	}).
	SetFile("file", path).
	Post(uploadURL)
```

`SetUploadCallback` 默认最小间隔为 200 毫秒，`SetUploadCallbackWithInterval` 可调整。非空回调默认让上传使用未知长度。此时 HTTP/1.1 服务端需要支持 chunked，HTTP/2 和 HTTP/3 使用各自的数据帧。回调应尽快返回。

## 下载到文件或 Writer

```go
resp, err := client.R().
	SetOutputFile("./downloads/archive.zip").
	Get(downloadURL)
```

统一目录：

```go
client.SetOutputDirectory("./downloads")
resp, err := client.R().SetOutputFile("archive.zip").Get(downloadURL)
```

Writer：

```go
var output bytes.Buffer
resp, err := client.R().SetOutput(&output).Get(downloadURL)
```

下载进度使用 `SetDownloadCallback` 或 `SetDownloadCallbackWithInterval`。保存时响应体直接复制到目标。普通请求的 `SetOutput` 会关闭实现了 `io.Closer` 的输出。复制和关闭都失败时返回复制错误。单独的关闭错误也会返回。

## 手工流式读取

```go
resp, err := client.R().
	DisableAutoReadResponse().
	Get(downloadURL)
if err != nil {
	return err
}
defer resp.Body.Close()

_, err = io.Copy(destination, resp.Body)
```

手工读取必须关闭 body；读到 EOF 有利于连接复用。仍可通过 `SetMaxResponseSize` 对流式读取设置上限。

## 并行分片下载

```go
err := client.NewParallelDownload(downloadURL).
	SetOutputFile("archive.zip").
	SetConcurrency(8).
	SetSegmentSize(16 << 20).
	Do(ctx)
```

服务端的 HEAD 需要返回成功状态和正的 `Content-Length`。分片请求使用 `Accept-Encoding: identity`，多片时要求 206，单片覆盖完整文件时也接受 200。每片校验实际字节数。如果返回 `Content-Range`，区间必须匹配，总长可为 `*`。HEAD 给出强 ETag 时用它发送 `If-Range`，并拒绝不同的 ETag。服务器省略区间或版本信息时，仅凭字节数无法确认内容和版本。

每次下载独占一个临时文件，`SetTempRootDir` 可选择存放目录。所有分片完成并通过检查后才打开输出，需预留一份完整文件的临时空间。最终写入失败可能留下部分内容。`ParallelDownload.SetOutput` 的 writer 由调用方关闭。

完整本地示例：[upload_download_test.go](examples/upload_download_test.go)。
