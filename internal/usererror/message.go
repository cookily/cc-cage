// Package usererror describes known system failures without exposing raw
// command arguments, network responses or credentials in the user interface.
package usererror

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"unicode"
)

type failure struct {
	message string
	cause   error
}

func (e *failure) Error() string { return e.message }
func (e *failure) Unwrap() error { return e.cause }

func New(action, reason, next string, cause error) error {
	return Titled(action+"失败", reason, next, cause)
}

// Titled is New for a title that already names the outcome, such as
// "TLS 握手超时": New would make it "TLS 握手超时失败".
func Titled(title, reason, next string, cause error) error {
	return &failure{message: title + "：" + strings.TrimRight(reason, "。；;") + "。" + next, cause: cause}
}

func Wrap(action string, cause error, next string) error {
	if cause == nil {
		return nil
	}
	reason := Reason(cause)
	if reason == "" {
		reason = "未能取得可识别的错误原因"
	}
	return New(action, reason, next, cause)
}

// Existing Chinese validation messages describe product rules and must survive
// unchanged. Unknown system exceptions receive an operation and a next step.
func Display(action string, cause error, next string) error {
	if cause == nil {
		return nil
	}
	switch cause.(type) {
	case *fs.PathError, *os.SyscallError, syscall.Errno, *exec.ExitError, net.Error:
		return Wrap(action, cause, next)
	}
	if strings.IndexFunc(cause.Error(), func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
		return cause
	}
	return Wrap(action, cause, next)
}

func Reason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "操作已取消"
	}
	if TimedOut(err) {
		return "等待响应超时"
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "无法解析服务器域名"
	}
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var certificate x509.CertificateInvalidError
	var record tls.RecordHeaderError
	if errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &certificate) {
		return "服务器证书验证未通过"
	}
	// net/http replaces the record header error with this sentinel when the
	// peer answered a TLS ClientHello with plain HTTP.
	if errors.Is(err, http.ErrSchemeMismatch) {
		return "服务器在加密连接上返回了明文 HTTP 响应，协议或端口可能不匹配"
	}
	if errors.As(err, &record) {
		return "服务器没有返回有效的加密连接响应"
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "系统拒绝访问所需文件或目录"
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return "所需文件或程序不存在"
	case errors.Is(err, syscall.ENOSPC) || runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(112)) || errors.Is(err, syscall.Errno(39))):
		return "磁盘剩余空间不足"
	case errors.Is(err, syscall.EROFS):
		return "目标磁盘为只读，无法写入"
	case ConnRefused(err):
		return "目标服务拒绝了连接"
	case ConnReset(err), errors.Is(err, syscall.EPIPE), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "连接在返回完整结果前中断"
	case Unreachable(err):
		return "当前网络无法到达目标服务"
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Sprintf("程序提前结束（退出码 %d），未返回可识别的原因", exit.ExitCode())
	}
	return ""
}

// Windows sockets report WSA codes, which the portable syscall constants
// (ECONNRESET and the like) do not match there: a reset connection is 10054,
// not syscall.ECONNRESET. Each check below takes both.
func winsock(err error, codes ...syscall.Errno) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	for _, code := range codes {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

// ConnReset: the peer or something on the way (a firewall, a proxy) closed
// the connection. 10053 is the local stack aborting it.
func ConnReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || winsock(err, 10053, 10054)
}

// ConnRefused: nothing listens at the address (WSAECONNREFUSED 10061).
func ConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || winsock(err, 10061)
}

// Unreachable: no route to the network or host (10051, 10065).
func Unreachable(err error) bool {
	return errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || winsock(err, 10051, 10065)
}

// TimedOut: a deadline passed, or the connect attempt got no answer
// (WSAETIMEDOUT 10060, which net.Error does not count as a timeout). Any
// error that says Timeout() counts, not only a net.Error: the host
// download's own bounded attempt has no Temporary().
func TimedOut(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() ||
		errors.Is(err, syscall.ETIMEDOUT) || winsock(err, 10060)
}

// Causes is the chain of errors behind err for the event log, one level per
// part, skipping a level that says no more than the one before it. The
// system error code ends it when there is one. The log redacts addresses.
func Causes(err error) string {
	var parts []string
	last := err.Error()
	for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(cause) {
		if text := cause.Error(); text != "" && !strings.Contains(last, text) {
			parts = append(parts, text)
			last = text
		}
	}
	var code syscall.Errno
	if errors.As(err, &code) {
		parts = append(parts, fmt.Sprintf("errno %d", uintptr(code)))
	}
	if len(parts) == 0 {
		return "<nil>"
	}
	return strings.Join(parts, " | ")
}
