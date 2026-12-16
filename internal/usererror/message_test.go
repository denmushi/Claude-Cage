package usererror

import (
	"context"
	"crypto/x509"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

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

func TestCodedFailureNamesItselfInTheMessageAndTheChain(t *testing.T) {
	cause := errors.New("cause")
	err := Coded("node.connect.refused", "连接代理节点", "节点拒绝了连接；", "外网保持关闭。", cause)
	if err.Error() != "连接代理节点失败：节点拒绝了连接。外网保持关闭。（代码 node.connect.refused）" {
		t.Fatal(err)
	}
	if !errors.Is(err, cause) || Code(err) != "node.connect.refused" {
		t.Fatalf("cause or code lost: %q", Code(err))
	}
	// The outermost code wins; a plain failure around a coded one keeps it.
	if got := Code(New("启动环境", "检查未通过", "", err)); got != "node.connect.refused" {
		t.Fatalf("code through a plain failure = %q", got)
	}
	if got := Code(Coded("outer.code", "启动环境", "检查未通过", "", err)); got != "outer.code" {
		t.Fatalf("outermost code = %q", got)
	}
	if Code(errors.New("plain")) != "" || Code(nil) != "" || Code(New("a", "b", "", nil)) != "" {
		t.Fatal("a failure without a code reported one")
	}
}
