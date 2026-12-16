package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// All operations run locally inside the selected guest. The client can neither
// supply paths nor change apt arguments, and only a recent preview can clean.
const inspectGuestSpace = `sudo -n /usr/bin/python3 -I - <<'PY'
import json, os, stat
from pathlib import Path
disk = os.statvfs("/")
archives = Path("/var/cache/apt/archives")
size = 0
for directory in (archives, archives / "partial"):
    try:
        for entry in directory.iterdir():
            if entry.name == "lock":
                continue
            try:
                info = entry.lstat()
            except FileNotFoundError:
                continue
            if stat.S_ISREG(info.st_mode):
                size += info.st_blocks * 512
    except FileNotFoundError:
        pass
print(json.dumps(dict(total=disk.f_blocks*disk.f_frsize, available=disk.f_bavail*disk.f_frsize, packages=size)))
PY`
const cleanGuestPackages = "sudo -n /usr/bin/apt-get -o Dir::Cache::archives=/var/cache/apt/archives clean"

func (s *Server) registerGuestDiskRecovery(mux *discoverableMux, execute func(context.Context, string) ([]byte, error)) {
	var plan, instance string
	var expires time.Time
	mux.HandleFunc("POST /api/environment/disk-space", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Action string `json:"action"`
			Plan   string `json:"plan_id"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		if input.Action != "inspect" && input.Action != "clean-packages" {
			http.Error(w, "缓存操作请求无效", 400)
			return
		}
		if !s.op.TryLock() {
			http.Error(w, "环境正在执行其他操作，请稍后重试", 409)
			return
		}
		defer s.op.Unlock()
		if !s.vmRunning() {
			http.Error(w, "请先启动环境", 409)
			return
		}
		run, _ := s.cacheMaintenanceRun()
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		if input.Action == "clean-packages" {
			if plan == "" || input.Plan != plan || instance != run || time.Now().After(expires) {
				http.Error(w, "清理预览已失效，请重新盘点并选择缓存", 409)
				return
			}
			plan = ""
			if _, err := execute(ctx, cleanGuestPackages); err != nil {
				requestError(w, errors.New("安装包缓存未能清理，请确认 APT 空闲后重新盘点"))
				return
			}
		}
		plan = ""
		data, err := execute(ctx, inspectGuestSpace)
		var info struct {
			Total     int64  `json:"total"`
			Available int64  `json:"available"`
			Packages  int64  `json:"packages"`
			Plan      string `json:"plan_id,omitempty"`
		}
		if err != nil || json.Unmarshal(data, &info) != nil || info.Total <= 0 || info.Available < 0 || info.Available > info.Total || info.Packages < 0 {
			requestError(w, errors.New("无法读取客机磁盘用量"))
			return
		}
		if info.Packages > 0 {
			plan = randomToken()
			instance = run
			expires = time.Now().Add(5 * time.Minute)
			info.Plan = plan
		}
		jsonReply(w, info)
	})
}
