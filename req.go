package req

import (
	"bytes"
	"net/http"
	"net/url"
)

type kv struct {
	Key   string
	Value string
}

// ContentDisposition represents parameters in `Content-Disposition`
// MIME header of multipart request.
type ContentDisposition struct {
	kv []kv
}

// Add appends a key-value parameter to the Content-Disposition value.
// Add 向 Content-Disposition 值追加一个键值参数。
func (c *ContentDisposition) Add(key, value string) *ContentDisposition {
	c.kv = append(c.kv, kv{Key: key, Value: value})
	return c
}

// FileUpload represents a "form-data" multipart
type FileUpload struct {
	// "name" parameter in `Content-Disposition`
	ParamName string
	// "filename" parameter in `Content-Disposition`
	FileName string
	// The file to be uploaded.
	GetFileContent GetContentFunc
	// Optional file length in bytes.
	FileSize int64
	// Optional Content-Type
	ContentType string

	// Optional extra ContentDisposition parameters.
	// According to the HTTP specification, this should be nil,
	// but some servers may not follow the specification and
	// requires `Content-Disposition` parameters more than just
	// "name" and "filename".
	ExtraContentDisposition *ContentDisposition
}

// UploadInfo is the information for each UploadCallback call.
type UploadInfo struct {
	// parameter name in multipart upload
	ParamName string
	// filename in multipart upload
	FileName string
	// total file length in bytes.
	FileSize int64
	// uploaded file length in bytes.
	UploadedSize int64
}

// UploadCallback is the callback which will be invoked during
// multipart upload.
// UploadCallback 是 multipart 上传过程中调用的进度回调。
type UploadCallback func(info UploadInfo)

// DownloadInfo is the information for each DownloadCallback call.
type DownloadInfo struct {
	// Response is the corresponding Response during download.
	Response *Response
	// downloaded body length in bytes.
	DownloadedSize int64
}

// DownloadCallback is the callback which will be invoked during
// response body download.
// DownloadCallback 是下载响应体过程中调用的进度回调。
type DownloadCallback func(info DownloadInfo)

func cloneUrlValues(v url.Values) url.Values {
	return url.Values(http.Header(v).Clone())
}

func appendURLValues(dst, src url.Values) url.Values {
	if dst == nil {
		dst = make(url.Values, len(src))
	}
	for k, values := range src {
		if len(values) == 1 {
			dst.Add(k, values[0])
		} else if len(values) > 1 {
			dst[k] = append(dst[k], values...)
		}
	}
	return dst
}

// convertHeaderToString converts http header to a string.
func convertHeaderToString(h http.Header) string {
	if h == nil {
		return ""
	}
	buf := new(bytes.Buffer)
	h.Write(buf)
	return buf.String()
}
