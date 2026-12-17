package llm

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrorClass 是模型调用错误的粗分类，决定路由层「是否切换、怎么处理」。
type ErrorClass string

const (
	// ClassRetryable 可恢复：退避后重试，或切换到下一优先级模型。
	ClassRetryable ErrorClass = "retryable"
	// ClassQuota 配额/余额耗尽：告警，不重试不切换。
	// 配额通常是账号级问题，切到备用模型只会白费备用额度，故不熔断不切换。
	ClassQuota ErrorClass = "quota"
	// ClassBadRequest 请求本身有问题（参数错、base_url 错）：改请求，不切模型。
	ClassBadRequest ErrorClass = "bad_request"
	// ClassAuth 鉴权失败：告警，不切模型。
	ClassAuth ErrorClass = "auth"
	// ClassContextTooLong 上下文超长：第一版直接失败，不切模型。
	ClassContextTooLong ErrorClass = "context_too_long"
	// ClassOther 未分类：保守起见视为不可切换，直接失败。
	ClassOther ErrorClass = "other"
)

// ClassError 是带分类的模型调用错误。
type ClassError struct {
	Class ErrorClass
	Err   error
}

func (e *ClassError) Error() string { return e.Err.Error() }
func (e *ClassError) Unwrap() error { return e.Err }

// Classify 返回错误所属分类；nil 返回空串。
func Classify(err error) ErrorClass {
	if err == nil {
		return ""
	}
	var ce *ClassError
	if errors.As(err, &ce) {
		return ce.Class
	}
	return ClassOther
}

// classifyStatus 根据 HTTP 状态码与响应体分类错误。
func classifyStatus(status int, body string) ErrorClass {
	switch {
	case status == http.StatusTooManyRequests:
		// 429 分两种：配额耗尽（不可恢复） vs 临时限流（可退避切换）。
		if strings.Contains(strings.ToLower(body), "insufficient_quota") ||
			strings.Contains(strings.ToLower(body), "quota") && strings.Contains(strings.ToLower(body), "exceed") {
			return ClassQuota
		}
		return ClassRetryable
	case status >= 500:
		return ClassRetryable
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ClassAuth
	case status == http.StatusBadRequest || status == http.StatusNotFound:
		// 上下文超长常以 400 + context length 返回，单独识别。
		if strings.Contains(strings.ToLower(body), "context") &&
			strings.Contains(strings.ToLower(body), "length") {
			return ClassContextTooLong
		}
		return ClassBadRequest
	default:
		return ClassOther
	}
}

// wrapStatusError 把状态码错误包装成 ClassError，供路由层分类。
// msg 应为不含 "llm:" 前缀的裸消息，这里统一补上前缀。
func wrapStatusError(status int, body string, msg string) error {
	return &ClassError{Class: classifyStatus(status, body), Err: fmt.Errorf("llm: %s", msg)}
}
