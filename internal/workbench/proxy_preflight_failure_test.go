package workbench

import (
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

func TestSetupPreflightFailureDoesNotGuessAtAKnownStep(t *testing.T) {
	unknown := setupProxyPreflightFailure(usererror.New("代理连接", "未能通过所选代理建立连接", "外网保持关闭。", cage.ErrProxyConnectFailed))
	if !strings.Contains(unknown.Error(), "首跳状态未确定") {
		t.Fatalf("a failure of unknown step lost its hint: %v", unknown)
	}
	known := setupProxyPreflightFailure(usererror.Coded("node.connect.refused", "连接代理节点", "所选代理节点拒绝了连接，它的端口没有开放", "外网保持关闭。", cage.ErrProxyConnectFailed))
	message := known.Error()
	if strings.Contains(message, "首跳状态未确定") || !strings.Contains(message, "所选代理节点拒绝了连接") || !strings.HasSuffix(message, "（代码 node.connect.refused）") {
		t.Fatalf("the step the core named was blurred: %s", message)
	}
	if usererror.Code(known) != "node.connect.refused" {
		t.Fatalf("code = %q", usererror.Code(known))
	}
}
