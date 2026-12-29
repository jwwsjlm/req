package req

import (
	"math/rand"
	"time"
)

func defaultGetRetryInterval(resp *Response, attempt int) time.Duration {
	return 100 * time.Millisecond
}

// RetryConditionFunc is a retry condition, which determines
// whether the request should retry.
// RetryConditionFunc 根据响应和错误决定当前请求是否应重试。
type RetryConditionFunc func(resp *Response, err error) bool

// RetryHookFunc is a retry hook which will be executed before a retry.
// RetryHookFunc 是每次重试前执行的回调。
type RetryHookFunc func(resp *Response, err error)

// GetRetryIntervalFunc is a function that determines how long should
// sleep between retry attempts.
// GetRetryIntervalFunc 根据响应和尝试序号计算下一次重试前的等待时间。
type GetRetryIntervalFunc func(resp *Response, attempt int) time.Duration

func backoffInterval(base, limit time.Duration) GetRetryIntervalFunc {
	return func(_ *Response, attempt int) time.Duration {
		if base <= 0 || limit <= 0 {
			return 0
		}
		delay := limit
		attempt = max(attempt, 0)
		if base <= limit>>attempt { // Check the cap before shifting to avoid overflow.
			delay = base << attempt
		}
		if delay == 1 {
			return delay
		}
		half := int64(delay / 2)
		return time.Duration(half + rand.Int63n(half))
	}
}

func newDefaultRetryOption() *RetryOption {
	return &RetryOption{
		GetRetryInterval: defaultGetRetryInterval,
	}
}

// RetryOption controls the retry behavior of a request.
// It is typically configured via Client.SetCommonRetry* or Request.SetRetry*
// methods and can be read from middleware with Request.GetRetryOption.
//
// MaxRetries is the maximum number of retries (not including the initial
// attempt). A negative value means retry infinitely. Zero means no retries.
// GetRetryOption may still return a non-nil option if only non-count setters
// (interval, condition, or hook) were used while leaving MaxRetries at zero.
type RetryOption struct {
	MaxRetries       int
	GetRetryInterval GetRetryIntervalFunc
	RetryConditions  []RetryConditionFunc
	RetryHooks       []RetryHookFunc
}

// Clone returns a deep copy of RetryOption.
// Clone 返回 RetryOption 的深拷贝；nil 接收者返回 nil。
func (ro *RetryOption) Clone() *RetryOption {
	if ro == nil {
		return nil
	}
	o := &RetryOption{
		MaxRetries:       ro.MaxRetries,
		GetRetryInterval: ro.GetRetryInterval,
	}
	o.RetryConditions = append(o.RetryConditions, ro.RetryConditions...)
	o.RetryHooks = append(o.RetryHooks, ro.RetryHooks...)
	return o
}
