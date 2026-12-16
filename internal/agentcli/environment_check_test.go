package agentcli

import (
	"encoding/json"
	"testing"
)

func TestEnvironmentCheckReportsClosedNetwork(t *testing.T) {
	for _, c := range []struct{ status, code, next string }{
		{`{"ready":true,"vm_running":true,"network_open":true,"safety":{"gate":{"mode":"open"}}}`, "environment_ready", ""},
		{`{"ready":true,"vm_running":true}`, "environment_ready", ""},
		{`{"ready":true,"vm_running":true,"network_paused":true,"network_open":false}`, "network_paused", "network.check"},
		{`{"ready":true,"vm_running":true,"network_open":false,"safety":{"gate":{"mode":"checking"}}}`, "network_checking", "status"},
		{`{"ready":true,"vm_running":true,"network_open":false,"safety":{"gate":{"mode":"closed"}}}`, "network_closed", "network.check"},
		{`{"ready":true,"vm_running":true,"network_open":false,"network_error":"proxy down"}`, "network_not_ready", "inspect_network_policy"},
		{`{"ready":false,"vm_running":false,"network_paused":true,"network_open":false}`, "environment_not_ready", "environment.start"},
		{`{"vm_running":false,"untracked_base_build":{"instance":"base-building"}}`, "untracked_base_build", "environment.stop"},
		{`{"job":{"id":"active","running":true},"untracked_base_build":{"instance":"base-building"}}`, "job_running", "job active"},
		{`{"untracked_base_build":{"instance":"base-building"},"job":{"kind":"start","error":"APT","recovery":"package-manager-busy"}}`, "untracked_base_build", "environment.stop"},
		{`{"job":{"id":"j","kind":"start","error":"配置桌面服务失败","recovery":"package-manager-busy"}}`, "package_manager_busy", "environment.start"},
		{`{"job":{"id":"j","kind":"start","error":"配置桌面服务失败"}}`, "job_failed", "diagnostics"},
	} {
		code, _, next := environmentCheck(json.RawMessage(c.status))
		if code != c.code || next != c.next {
			t.Errorf("%s: got %s/%s, want %s/%s", c.status, code, next, c.code, c.next)
		}
	}
}
