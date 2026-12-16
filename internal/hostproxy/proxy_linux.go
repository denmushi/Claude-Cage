package hostproxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

var errReadGSettings = errors.New("无法读取主机桌面代理设置，请检查代理软件或设置 HTTPS_PROXY；未切换直连")

func systemProxy(req *http.Request) (*url.URL, error) {
	program, err := exec.LookPath("gsettings")
	if errors.Is(err, exec.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errReadGSettings
	}
	ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "list-recursively", "org.gnome.system.proxy")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	output, err := cmd.Output()
	if err != nil {
		// A non-GNOME desktop can ship gsettings without desktop schemas.
		// Only accept the exact GLib diagnostics for an absent root schema.
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 && ctx.Err() == nil && len(output) == 0 {
			switch strings.TrimSpace(string(exit.Stderr)) {
			case "No schemas installed", "No such schema “org.gnome.system.proxy”", "No such schema 'org.gnome.system.proxy'":
				return nil, nil
			}
		}
		return nil, errReadGSettings
	}
	return gnomeProxy(req, string(output))
}

func gnomeProxy(req *http.Request, settings string) (*url.URL, error) {
	values := map[string]string{}
	for _, line := range strings.Split(settings, "\n") {
		parts := strings.SplitN(line, " ", 3)
		if len(parts) == 3 {
			values[parts[0]+" "+parts[1]] = strings.Trim(parts[2], " '")
		}
	}
	switch values["org.gnome.system.proxy mode"] {
	case "auto":
		return nil, errors.New("此 Linux 构建暂不解析桌面 PAC，请启用主机 TUN 或设置 HTTPS_PROXY 后继续下载")
	case "manual":
		address := func(protocol string) string {
			prefix := "org.gnome.system.proxy." + protocol + " "
			host, port := values[prefix+"host"], values[prefix+"port"]
			if host == "" || port == "0" || port == "" {
				return ""
			}
			scheme := "http://"
			if protocol == "socks" {
				scheme = "socks5://"
			}
			return scheme + net.JoinHostPort(host, port)
		}
		httpProxy, httpsProxy, socks := address("http"), address("https"), address("socks")
		if values["org.gnome.system.proxy use-same-proxy"] == "true" {
			httpsProxy = httpProxy
		}
		if httpProxy == "" {
			httpProxy = socks
		}
		if httpsProxy == "" {
			httpsProxy = socks
		}
		bypass := strings.Trim(values["org.gnome.system.proxy ignore-hosts"], "[]")
		var hosts []string
		for _, entry := range strings.Split(bypass, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			if value, err := strconv.Unquote(strings.ReplaceAll(entry, "'", "\"")); err == nil {
				hosts = append(hosts, value)
			}
		}
		return staticProxy(req, httpProxy, httpsProxy, strings.Join(hosts, ","))
	case "none":
		return nil, nil
	default:
		return nil, errReadGSettings
	}
}
