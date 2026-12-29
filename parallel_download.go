package req

import (
	"context"
	"fmt"
	"io"
	"net/http"
	urlpkg "net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

type ParallelDownload struct {
	url         string
	client      *Client
	concurrency int
	output      io.Writer
	filename    string
	segmentSize int64
	perm        os.FileMode
	tempRootDir string
}

type segmentDownloadKey struct{}

// SetSegmentSize sets the size in bytes of each ranged download segment.
// SetSegmentSize 设置每个分段下载区间的字节数；非正值会在 Do 中恢复为默认值。
func (pd *ParallelDownload) SetSegmentSize(segmentSize int64) *ParallelDownload {
	pd.segmentSize = segmentSize
	return pd
}

// SetTempRootDir sets the parent directory used for the temporary download file.
// SetTempRootDir 设置分段下载临时文件的父目录。
func (pd *ParallelDownload) SetTempRootDir(tempRootDir string) *ParallelDownload {
	pd.tempRootDir = tempRootDir
	return pd
}

// SetFileMode sets the permission bits used when creating the output file.
// SetFileMode 设置创建输出文件时使用的权限位；零值会在 Do 中使用默认权限。
func (pd *ParallelDownload) SetFileMode(perm os.FileMode) *ParallelDownload {
	pd.perm = perm
	return pd
}

// SetConcurrency sets the number of concurrent segment workers.
// SetConcurrency 设置并发分段 worker 数；非正值会在 Do 中使用默认值。
func (pd *ParallelDownload) SetConcurrency(concurrency int) *ParallelDownload {
	pd.concurrency = concurrency
	return pd
}

// SetOutput writes the merged download to output when output is non-nil.
// SetOutput 在 output 非 nil 时将合并后的下载内容写入该 writer。
func (pd *ParallelDownload) SetOutput(output io.Writer) *ParallelDownload {
	if output != nil {
		pd.output = output
	}
	return pd
}

// SetOutputFile sets the destination filename used when no output writer is configured.
// SetOutputFile 设置未配置输出 writer 时使用的目标文件名。
func (pd *ParallelDownload) SetOutputFile(filename string) *ParallelDownload {
	pd.filename = filename
	return pd
}

// Do downloads the resource with ranged requests and writes it after all segments pass validation.
// Do 使用 Range 请求并行下载。所有分段校验通过后才写入目标，服务端必须提供有效的 Content-Length。
func (pd *ParallelDownload) Do(ctx ...context.Context) (err error) {
	head := pd.client.Head(pd.url).SetHeader("Accept-Encoding", "identity")
	resp := head.Do(ctx...)
	if resp.Response != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if resp.Err != nil {
		return resp.Err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HEAD %s: status %d", pd.url, resp.StatusCode)
	}
	total := resp.ContentLength
	if total <= 0 {
		return fmt.Errorf("bad content length: %d", total)
	}
	size, workers := pd.segmentSize, pd.concurrency
	if size <= 0 {
		size = 1 << 30
	}
	if workers <= 0 {
		workers = 5
	}
	if pd.tempRootDir != "" {
		if err := os.MkdirAll(pd.tempRootDir, 0755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(pd.tempRootDir, "req-download-*")
	if err != nil {
		return err
	}
	defer func() {
		if e := tmp.Close(); err == nil {
			err = e
		}
		if e := os.Remove(tmp.Name()); err == nil {
			err = e
		}
	}()

	// Workers only write disjoint intervals. Wait for every writer before reading or unlinking.
	etag := resp.GetHeader("ETag")
	if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		etag = ""
	}
	work, cancel := context.WithCancelCause(context.WithValue(head.Context(), segmentDownloadKey{}, true))
	defer cancel(nil)
	segments := 1 + (total-1)/size
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(int64(workers), segments) {
		wg.Go(func() {
			for work.Err() == nil {
				i := next.Add(1) - 1
				if i >= segments || i < 0 {
					return
				}
				start := i * size
				if err := pd.downloadSegment(work, tmp, start, min(size, total-start), total, etag); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if err := context.Cause(work); err != nil {
		return err
	}
	out, closer, err := pd.getOutputFile()
	if err != nil {
		return err
	}
	if closer != nil {
		defer func() {
			if e := closer.Close(); err == nil {
				err = e
			}
		}()
	}
	// CopyN drops a writer error returned alongside the last byte.
	n, err := io.Copy(out, io.LimitReader(tmp, total))
	if err == nil && n != total {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (pd *ParallelDownload) downloadSegment(ctx context.Context, tmp *os.File, start, size, total int64, etag string) error {
	span := fmt.Sprintf("%d-%d", start, start+size-1)
	if pd.client.DebugLog {
		pd.client.log.Debugf("downloading segment %s", span)
	}
	req := pd.client.Get(pd.url).SetHeader("Range", "bytes="+span).SetHeader("Accept-Encoding", "identity")
	if etag != "" {
		req.SetHeader("If-Range", etag)
	}
	resp := req.DisableAutoReadResponse().Do(ctx)
	if resp.Response != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if resp.Err != nil {
		return resp.Err
	}
	if resp.StatusCode != http.StatusPartialContent && !(resp.StatusCode == http.StatusOK && size == total) {
		return fmt.Errorf("range %s: unexpected status %d", span, resp.StatusCode)
	}
	if got := resp.GetHeader("ETag"); etag != "" && got != "" && got != etag {
		return fmt.Errorf("range %s: ETag changed", span)
	}
	if enc := resp.GetHeader("Content-Encoding"); resp.Uncompressed || enc != "" && !strings.EqualFold(enc, "identity") {
		return fmt.Errorf("range %s: expected identity encoding", span)
	}
	if cr := resp.GetHeader("Content-Range"); cr != "" &&
		!strings.EqualFold(cr, fmt.Sprintf("bytes %s/%d", span, total)) && !strings.EqualFold(cr, "bytes "+span+"/*") {
		return fmt.Errorf("range %s: unexpected Content-Range %q", span, cr)
	}
	n, err := io.Copy(io.NewOffsetWriter(tmp, start), io.LimitReader(resp.Body, size))
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("range %s: got %d bytes: %w", span, n, io.ErrUnexpectedEOF)
	}
	// Probe for excess data without ever writing into the next worker's range.
	var extra [1]byte
	if _, err = io.ReadFull(resp.Body, extra[:]); err == nil {
		return fmt.Errorf("range %s: body longer than %d bytes", span, size)
	}
	if err != io.EOF {
		return err
	}
	return nil
}

func (pd *ParallelDownload) getOutputFile() (io.Writer, io.Closer, error) {
	if pd.output != nil {
		return pd.output, nil, nil
	}
	filename := pd.filename
	if filename == "" {
		u, err := urlpkg.Parse(pd.url)
		if err != nil {
			return nil, nil, err
		}
		filename = path.Base(u.Path)
		if filename == "." || filename == "/" {
			filename = "download"
		}
	}
	if pd.client.outputDirectory != "" && !filepath.IsAbs(filename) {
		filename = filepath.Join(pd.client.outputDirectory, filename)
	}
	perm := pd.perm
	if perm == 0 {
		perm = 0777
	}
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	return file, file, err
}
