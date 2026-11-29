package usererror

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// A title that already names the outcome is not followed by another "失败".
func TestTitledKeepsTheTitleAndCause(t *testing.T) {
	cause := errors.New("eof")
	err := Titled("TLS 握手超时", "主检测服务：等待响应超时。", "外网保持关闭。", cause)
	if got := err.Error(); got != "TLS 握手超时：主检测服务：等待响应超时。外网保持关闭。" || !errors.Is(err, cause) {
		t.Fatalf("Titled = %q", got)
	}
	if got := New("连接代理", "超时", "重试。", nil).Error(); got != "连接代理失败：超时。重试。" {
		t.Fatalf("New = %q", got)
	}
}

func TestKnownFailureIsReadableAndPreservesCause(t *testing.T) {
	for _, tc := range []struct {
		cause  error
		reason string
	}{
		{context.DeadlineExceeded, "超时"},
		{&url.Error{Op: "GET", URL: "https://user:private@example.com/secret", Err: &net.DNSError{Err: "no such host", Name: "secret.example"}}, "域名"},
		{&fs.PathError{Op: "open", Path: "/private-secret/file", Err: fs.ErrPermission}, "拒绝访问"},
		{syscall.ENOSPC, "空间不足"},
		{syscall.ECONNREFUSED, "拒绝了连接"},
		{x509.UnknownAuthorityError{}, "证书"},
		{&url.Error{Op: "Get", URL: "https://user:private@example.com/", Err: http.ErrSchemeMismatch}, "明文 HTTP 响应"},
	} {
		err := Wrap("连接更新源", tc.cause, "请检查所选代理。")
		if !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), "连接更新源") || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe or vague error: %v", err)
		}
		if !errors.Is(err, tc.cause) {
			t.Fatal("original error identity lost")
		}
	}
	precise := errors.New("上传窗口已关闭，请重新选择文件")
	if Display("上传", precise, "") != precise {
		t.Fatal("specific application message was replaced")
	}
	localized := &fs.PathError{Op: "open", Path: "/Users/测试用户/private-secret", Err: fs.ErrPermission}
	if message := Display("保存配置", localized, "请检查写入权限。").Error(); !strings.Contains(message, "拒绝访问") || strings.Contains(message, "private-secret") {
		t.Fatalf("localized system error bypassed safe explanation: %s", message)
	}
}

// An error that only says Timeout() — the host download's bounded attempt,
// the DNS bootstrap's — is a timeout too, not 「原因未识别」.
type onlyTimeout struct{}

func (onlyTimeout) Error() string { return "no answer within 12s" }
func (onlyTimeout) Timeout() bool { return true }

func TestTimedOutTakesAnyTimeoutError(t *testing.T) {
	if !TimedOut(fmt.Errorf("direct: %w", onlyTimeout{})) {
		t.Fatal("an error with Timeout() only was not taken as a timeout")
	}
}

// Windows sockets report WSA codes; the portable checks take them as well.
func TestWindowsSocketCodesAreNamed(t *testing.T) {
	wrap := func(op string, code syscall.Errno) error {
		return &net.OpError{Op: op, Net: "tcp", Err: os.NewSyscallError(op, code)}
	}
	if !ConnReset(wrap("read", syscall.ECONNRESET)) || !ConnRefused(wrap("dial", syscall.ECONNREFUSED)) || !TimedOut(wrap("dial", syscall.ETIMEDOUT)) {
		t.Fatal("portable codes")
	}
	if runtime.GOOS != "windows" {
		if ConnReset(wrap("read", 10054)) {
			t.Fatal("a WSA code matched outside Windows")
		}
		return
	}
	for _, tc := range []struct {
		code syscall.Errno
		want string
	}{
		{10053, "连接在返回完整结果前中断"},
		{10054, "连接在返回完整结果前中断"},
		{10060, "等待响应超时"},
		{10061, "目标服务拒绝了连接"},
		{10051, "当前网络无法到达目标服务"},
		{10065, "当前网络无法到达目标服务"},
	} {
		if got := Reason(wrap("connectex", tc.code)); got != tc.want {
			t.Errorf("%d: %q, want %q", tc.code, got, tc.want)
		}
	}
}

// The event log gets every level behind an error once, and the system code.
func TestCausesListsTheChain(t *testing.T) {
	inner := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("wsarecv", syscall.Errno(10054))}
	// Fixed page messages hide their cause, as a failed download does.
	err := &failure{message: "导入订阅失败，原因未识别", cause: &failure{message: "订阅下载失败", cause: fmt.Errorf("connect: %w", inner)}}
	got := Causes(err)
	if got != "订阅下载失败 | connect: "+inner.Error()+" | errno 10054" {
		t.Fatalf("Causes = %q", got)
	}
	if Causes(errors.New("alone")) != "<nil>" {
		t.Fatal("an error without causes")
	}
}
