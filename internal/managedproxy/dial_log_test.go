package managedproxy

import (
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func TestInterfaceDialRefusedMatchesWindowsCoreLines(t *testing.T) {
	for _, line := range []string{
		`time="2026-11-28T10:00:00Z" level=warning msg="[TCP] dial CAGE (match InUser/cage) 127.0.0.1:50000 --> deb.debian.org:443 error: 203.0.113.5:443 connect error: dial tcp 203.0.113.5:443: connectex: The requested address is not valid in its context."`,
		"[ip] connect error: dial tcp [ip]: connectex: The requested address is not valid in its context.",
		"dial tcp [ip]: connectex: 在其上下文中，该请求的地址无效。",
	} {
		if !InterfaceDialRefused(line) {
			t.Fatalf("interface dial refusal not recognized: %s", line)
		}
	}
	for _, line := range []string{
		"[ip] connect error: dial tcp [ip]: connectex: No connection could be made because the target machine actively refused it.",
		"[ip] connect error: context deadline exceeded",
		"bind: The requested address is not valid in its context.",
		"[ip] connect error: REALITY authentication failed",
	} {
		if InterfaceDialRefused(line) {
			t.Fatalf("unrelated line recognized as interface dial refusal: %s", line)
		}
	}
}

func TestCoreLogStreamKeepsInterfaceDialRefusalRecognizable(t *testing.T) {
	profile := t.TempDir()
	store := diagnostics.New(profile)
	stream := CoreLogStream(store, profile, "warn")
	_, _ = stream.Write([]byte(`time="2026-11-28T10:00:00Z" level=warning msg="[TCP] dial CAGE (match InUser/cage) 127.0.0.1:50000 --> deb.debian.org:443 error: 203.0.113.5:443 connect error: dial tcp 203.0.113.5:443: connectex: The requested address is not valid in its context."` + "\n"))
	_ = stream.Close()
	events, err := store.EventsSince(time.Now().Add(-time.Minute), "proxy")
	if err != nil {
		t.Fatal(err)
	}
	refusals := 0
	for _, event := range events {
		if strings.Contains(event.Message, "203.0.113.5") {
			t.Fatalf("stored core log kept the node address: %s", event.Message)
		}
		if InterfaceDialRefused(event.Message) {
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("redacted interface dial refusal must stay recognizable, got %d in %+v", refusals, events)
	}
}
