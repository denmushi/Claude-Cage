package workbench

import (
	"strings"
	"testing"
)

func TestFilesystemBoundaryRequiresSharedRoundTripAndPrivateRefusal(t *testing.T) {
	for _, test := range []struct {
		name, private, data  string
		layout, shared, want bool
	}{
		{"round trip", "unreachable", "nonce:guest", true, true, true},
		{"not writable", "unreachable", "nonce", true, true, false},
		{"unexpected write", "unreachable", "changed", true, true, false},
		{"observation absent", "unreachable", "nonce:guest", true, false, false},
		{"private readable", "readable", "nonce:guest", true, true, false},
		{"private unknown", "unknown", "nonce:guest", true, true, false},
		{"unexpected mount", "unreachable", "nonce:guest", false, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			boundary := guestObservation{PrivateFile: test.private, SharedFile: test.shared}
			if got := filesystemBoundaryVerified(test.layout, boundary, test.data, "nonce"); got != test.want {
				t.Fatalf("boundary result=%t want=%t", got, test.want)
			}
		})
	}
}

func TestFilesystemBoundaryFailureDistinguishesUnmountFromScope(t *testing.T) {
	challenge := "nonce"
	roundTrip := challenge + ":guest"
	for _, test := range []struct {
		name, status, private, data string
		layout, shared              bool
		unmounted, scope            bool
	}{
		{"missing probe", "missing", "unreachable", challenge, true, false, true, false},
		{"legacy missing probe", "", "unreachable", challenge, true, false, true, false},
		{"bad layout", "missing", "unreachable", challenge, false, false, false, true},
		{"private readable", "missing", "readable", challenge, true, false, false, true},
		{"private unknown with share present", "", "unknown", "changed", true, false, false, true},
		{"readonly mount", "readonly", "unreachable", challenge, true, false, false, false},
		{"content mismatch", "mismatch", "unreachable", challenge, true, false, false, false},
		{"rewritten probe", "ok", "unreachable", roundTrip, true, true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			boundary := guestObservation{PrivateFile: test.private, SharedFile: test.shared, SharedFileStatus: test.status}
			evidence, remedy := filesystemBoundaryFailure(test.layout, boundary, test.data, challenge)
			text := evidence + "。" + remedy
			if strings.Contains(text, "基础共享已脱挂") != test.unmounted {
				t.Fatalf("unmounted=%t text=%s", test.unmounted, text)
			}
			scope := strings.Contains(text, "不要共享主目录") || strings.Contains(text, "挂载范围不符合预期")
			if scope != test.scope {
				t.Fatalf("scope=%t text=%s", test.scope, text)
			}
			if test.unmounted && strings.Contains(text, "不要共享主目录") {
				t.Fatalf("unmounted share was described as a scope error: %s", text)
			}
		})
	}
}
