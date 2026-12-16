// Package proxyimport reads node configurations from known local client data
// directories. It never starts a client, runs its scripts, or changes its files.
package proxyimport

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"go.yaml.in/yaml/v3"
)

// Config exposes display metadata only. Data and subscription credentials stay
// on the host; ID is a content-bound, session-specific handle, not a file path.
type Config struct {
	ID             string `json:"id"`
	SourceID       string `json:"-"`
	Client         string `json:"client"`
	Name           string `json:"name"`
	Current        bool   `json:"current"`
	Nodes          int    `json:"nodes"`
	Skipped        int    `json:"skipped"`
	Warning        string `json:"warning,omitempty"`
	Error          string `json:"error,omitempty"`
	Refreshable    bool   `json:"refreshable"`
	MigrationGuide bool   `json:"migration_guide,omitempty"`
	Data           []byte `json:"-"`
	URL            string `json:"-"`
}

// Layout selects how a client directory is read. Plain scans top-level
// config files; Verge and Party read the runtime config plus the client's
// profile index without running any enhancement scripts.
type Layout int

const (
	Plain Layout = iota
	Verge
	// Party is Clash Party (formerly Mihomo Party). Its root config.yaml holds
	// app settings, while mihomo runs from work/ with work/config.yaml.
	Party
	// OixCloud is FlClash for oixCloud. Its root config.yaml holds app settings
	// without nodes and profiles/*.yaml may be age-encrypted ciphertext or, in
	// the com.follow builds, a private container starting with "FLEN".
	OixCloud
	// Surge reads the INI-style .conf profiles of Surge for Mac.
	Surge
	// Nyanpasu is Clash Nyanpasu. Its runtime file moved between releases and
	// its root config files may hold only app or core settings.
	Nyanpasu
	// SakuraCat stores config.json and offline_cache.json in a private encoded
	// format, so the directory only yields a migration notice.
	SakuraCat
	// FlClash keeps its runtime config.yaml at the root and profiles as
	// profiles/<id>.yaml. The same directory holds Flutter's own JSON files,
	// such as shared_preferences.json, which are never node configs.
	FlClash
	// ClashMi is Clash Mi. profiles.json lists each profile by its file name
	// under profiles/ and records the one in use as current_id.
	ClashMi
	// Vortex clients on macOS share a cache path and bundle ID.
	VortexCache
)

const encryptedConfigError = "配置文件使用 age 加密，Cage 不会解密私有配置，无法直接导入。请从原客户端或服务商导出明文 Clash/Mihomo YAML 后通过“添加来源”导入，或手动添加节点"

const flenConfigError = "FlClash for oixCloud 的配置以私有加密格式保存，Cage 不会解密，无法直接导入。请从服务商用户中心或客户端的导出入口取得兼容的 Clash/Mihomo 订阅或 YAML 后通过“添加来源”导入，或手动添加节点"

const sakuraCatConfigError = "SakuraCat 的配置使用私有格式保存，Cage 不会读取或解密，也不能把它的本机代理端口当作节点。请通过 SakuraCat 支持的导出入口或服务商用户中心取得个人 Clash/Mihomo 订阅、YAML 或节点分享链接，再通过“添加来源”导入"

type Location struct {
	Client, Directory string
	Layout            Layout
	// Selected is the file name of the profile the client uses, when known.
	Selected string
}

// Locations also makes platform path rules testable without probing another
// user's home. Portable/custom locations remain available through file import.
func Locations(platform, home, dataHome, configHome string) []Location {
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	if dataHome == "" {
		switch platform {
		case "darwin":
			dataHome = filepath.Join(home, "Library", "Application Support")
		case "windows":
			dataHome = filepath.Join(home, "AppData", "Roaming")
		default:
			dataHome = filepath.Join(home, ".local", "share")
		}
	}
	// Clash Party is an Electron app; its userData lives under the config
	// home on Linux rather than the data home.
	partyHome := configHome
	if platform == "darwin" || platform == "windows" {
		partyHome = dataHome
	}
	// Clash Nyanpasu 1.6 and later use the platform config root (the data home
	// here on macOS and Windows); earlier releases used ~/.config on every
	// platform regardless of XDG_CONFIG_HOME.
	nyanpasuHome := filepath.Join(configHome, "clash-nyanpasu")
	if platform == "darwin" || platform == "windows" {
		nyanpasuHome = filepath.Join(dataHome, "Clash Nyanpasu", "config")
	}
	out := []Location{
		{"FlClash", filepath.Join(dataHome, "com.follow.clash"), FlClash, ""},
		{"FlClash for oixCloud", filepath.Join(dataHome, "com.oixcloud.clash"), OixCloud, ""},
		{"Clash Verge Rev", filepath.Join(dataHome, "io.github.clash-verge-rev.clash-verge-rev"), Verge, ""},
		// Clash Neo is a Verge fork and keeps the same profile layout.
		{"Clash Neo", filepath.Join(dataHome, "io.github.clash-neo"), Verge, ""},
		{"Clash Party", filepath.Join(partyHome, "mihomo-party"), Party, ""},
		{"Clash Nyanpasu", nyanpasuHome, Nyanpasu, ""},
		{"Clash Verge", filepath.Join(configHome, "clash-verge"), Verge, ""},
		{"Clash / ClashX", filepath.Join(configHome, "clash"), Plain, ""},
		{"Mihomo", filepath.Join(configHome, "mihomo"), Plain, ""},
		{"ShadowsocksR", filepath.Join(configHome, "shadowsocksr"), Plain, ""},
		{"Shadowsocks", filepath.Join(configHome, "shadowsocks"), Plain, ""},
	}
	if legacy := filepath.Join(home, ".config", "clash-nyanpasu"); legacy != nyanpasuHome {
		out = append(out, Location{"Clash Nyanpasu", legacy, Nyanpasu, ""})
	}
	if platform == "darwin" {
		// ClashX Meta keeps its YAML configs at the top level of
		// ~/.config/clash.meta; it does not read XDG_CONFIG_HOME.
		out = append(out, Location{"ClashX Meta", filepath.Join(home, ".config", "clash.meta"), Plain, ""})
		if custom := filepath.Join(configHome, "clash.meta"); custom != filepath.Join(home, ".config", "clash.meta") {
			out = append(out, Location{"ClashX Meta", custom, Plain, ""})
		}
		out = append(out, Location{"ShadowsocksX-NG", filepath.Join(home, ".ShadowsocksX-NG"), Plain, ""})
		// 飞鸟加速 on macOS runs Mihomo from
		// ~/Library/Application Support/com.fnjs.clash/clash/config.yaml.
		// clashExtra/ beside clash/ is another core the app starts; its
		// config.yaml is a runtime copy, so the scan root is the clash home.
		// Windows and Linux builds keep this client's files elsewhere and are
		// not registered.
		out = append(out, Location{"飞鸟加速", filepath.Join(dataHome, "com.fnjs.clash", "clash"), Plain, ""})
		out = append(out, Location{"Vortex (蓝天云 / SakuraCat)", filepath.Join(home, ".config", "com.vortex.helper"), VortexCache, ""})
		out = append(out, surgeProfileDirectories(home)...)
	}
	if platform == "windows" {
		out = append(out,
			Location{"FlClash", filepath.Join(dataHome, "com.follow", "FlClash"), FlClash, ""},
			Location{"FlClash", filepath.Join(dataHome, "com.follow", "clash"), FlClash, ""},
			Location{"FlClash for oixCloud", filepath.Join(dataHome, "com.oixcloud", "FlClash"), OixCloud, ""},
			Location{"FlClash for oixCloud", filepath.Join(dataHome, "com.follow", "FlClash for oixCloud"), OixCloud, ""},
			Location{"SakuraCat", filepath.Join(dataHome, "SakuraCat", "SakuraCat"), SakuraCat, ""},
			Location{"Clash Mi", filepath.Join(dataHome, "clashmi", "clashmi"), ClashMi, ""},
			Location{"Clash / Mihomo", filepath.Join(home, ".config", "clash"), Plain, ""},
			Location{"Clash Verge", filepath.Join(home, ".config", "clash-verge"), Verge, ""},
			Location{"ShadowsocksR", filepath.Join(dataHome, "ShadowsocksR"), Plain, ""})
	}
	return out
}

func Discover(key []byte) ([]Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, errors.New("无法读取当前用户的配置目录，请重新检测或手动导入文件")
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if runtime.GOOS == "windows" {
		dataHome = os.Getenv("APPDATA")
	}
	if runtime.GOOS == "darwin" {
		dataHome = ""
	}
	return Scan(Locations(runtime.GOOS, home, dataHome, os.Getenv("XDG_CONFIG_HOME")), key), nil
}

func Scan(locations []Location, key []byte) []Config {
	out := []Config{}
	seen := map[string]bool{}
	for _, loc := range locations {
		root, err := filepath.EvalSymlinks(loc.Directory)
		if err != nil || seen[root] {
			continue
		}
		seen[root] = true
		// providers is the directory, relative to root, that the client's
		// mihomo core uses to resolve proxy-provider cache paths.
		build := func(file, providers, name, remote string, current bool) (Config, bool, bool) {
			data, err := readWithin(root, file)
			if os.IsNotExist(err) {
				return Config{}, false, false
			}
			c := Config{Client: loc.Client, Name: displayName(name), Current: current}
			identity := filepath.Join(root, file)
			encrypted := false
			if err != nil {
				c.Error = "无法读取这份配置，请检查文件权限或改为手动导入"
			} else if loc.Layout == Surge {
				c.Data, c.Warning, err = surgeData(root, file)
				if err != nil {
					c.Error = err.Error()
				}
			} else if isAgeEncrypted(data) {
				encrypted = true
				c.Error = encryptedConfigError
			} else if loc.Layout == OixCloud && isFlenContainer(data) {
				encrypted = true
				c.Error = flenConfigError
			} else {
				c.Data, c.Warning, err = nodeData(root, providers, data)
				if err != nil {
					c.Error = "这份配置没有可导入的节点，或格式暂不支持；请从原软件导出 Clash/Mihomo 配置"
				}
			}
			if c.Error == "" {
				var preview managedproxy.Store
				if err := preview.Import(c.Name, "", c.Data, "preview", 0, ""); err != nil {
					c.Error = "这份配置没有可导入的节点；请从原软件导出含节点的 Clash/Mihomo 配置"
					// A Surge profile is converted here, so the importer's reasons
					// (such as a chain through a group) describe that profile.
					if errors.Is(err, managedproxy.ErrLocalProxyNode) || loc.Layout == Surge {
						c.Error = err.Error()
					} else if errors.Is(err, managedproxy.ErrSourceNodeDNS) {
						c.Error = err.Error() + "。请在原软件中把节点 DNS（dns.proxy-server-nameserver）改为远程 HTTPS DoH 地址后重新导出，或在 Cage 中手动添加节点"
					}
				} else {
					c.Nodes = len(preview.Sources[0].Nodes)
					c.Skipped = len(preview.Sources[0].Skipped)
				}
			}
			if u, err := url.Parse(remote); err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" {
				c.URL = remote
				c.Refreshable = true
			}
			signConfig(&c, identity, key)
			return c, true, encrypted
		}
		add := func(file, providers, name, remote string, current bool) {
			if c, ok, _ := build(file, providers, name, remote, current); ok {
				out = append(out, c)
			}
		}
		switch loc.Layout {
		case VortexCache:
			// Check only the directory entry; a .yaml suffix is not evidence
			// of a particular brand, encoding or importable node list.
			info, err := os.Lstat(filepath.Join(root, "config.yaml"))
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			notice := Config{Client: loc.Client, Name: "本机配置", Error: "检测到共享配置目录。私有缓存不能直接导入；如有服务商提供的明文 YAML 或订阅链接，请使用“添加来源”。", MigrationGuide: true}
			signConfig(&notice, filepath.Join(root, "config.yaml"), key)
			out = append(out, notice)
		case SakuraCat:
			// A future plain Clash/Mihomo config.json stays importable; anything
			// else is reported once without echoing file names or content.
			c, ok, _ := build("config.json", "", "当前生效配置", "", true)
			if ok && c.Error == "" {
				out = append(out, c)
				continue
			}
			var present []string
			for _, file := range []string{"config.json", "offline_cache.json"} {
				if info, err := os.Lstat(filepath.Join(root, file)); err == nil && info.Mode().IsRegular() {
					present = append(present, file)
				}
			}
			if len(present) == 0 {
				continue
			}
			notice := Config{Client: loc.Client, Name: "私有格式配置", Error: sakuraCatConfigError}
			signConfig(&notice, root, key, present...)
			out = append(out, notice)
		case OixCloud:
			var encryptedFiles, flenFiles []string
			var fallbackErrors []Config
			foundImportable := false
			for _, subdir := range []string{"", "profiles"} {
				files, err := listWithin(root, subdir)
				if err != nil {
					continue
				}
				count := 0
				for _, file := range files {
					if file.IsDir() {
						continue
					}
					ext := strings.ToLower(filepath.Ext(file.Name()))
					if (ext != ".yaml" && ext != ".yml" && ext != ".json" && ext != ".age") || flutterInternal[strings.ToLower(file.Name())] {
						continue
					}
					if count >= 32 {
						break
					}
					count++
					rel := file.Name()
					if subdir != "" {
						rel = filepath.Join(subdir, file.Name())
					}
					c, ok, encrypted := build(rel, "", file.Name(), "", subdir == "" && (file.Name() == "config.yaml" || file.Name() == "config.json"))
					if !ok {
						continue
					}
					if encrypted {
						if c.Error == flenConfigError {
							flenFiles = append(flenFiles, rel)
						} else {
							encryptedFiles = append(encryptedFiles, rel)
						}
						continue
					}
					if ext == ".age" {
						continue
					}
					if c.Error == "" {
						foundImportable = true
						out = append(out, c)
					} else {
						fallbackErrors = append(fallbackErrors, c)
					}
				}
			}
			if len(encryptedFiles) > 0 {
				sort.Strings(encryptedFiles)
				notice := Config{
					Client: loc.Client,
					Name:   "加密配置",
					Error:  encryptedConfigError,
				}
				signConfig(&notice, filepath.Join(root, "profiles"), key, encryptedFiles...)
				out = append(out, notice)
			}
			if len(flenFiles) > 0 {
				sort.Strings(flenFiles)
				notice := Config{Client: loc.Client, Name: "私有格式配置", Error: flenConfigError}
				signConfig(&notice, root, key, flenFiles...)
				out = append(out, notice)
			}
			if len(encryptedFiles) == 0 && len(flenFiles) == 0 && !foundImportable {
				out = append(out, fallbackErrors...)
			}
		case Party:
			add(filepath.Join("work", "config.yaml"), "work", "当前生效配置", "", true)
			data, err := readWithin(root, "profile.yaml")
			if err != nil {
				continue
			}
			var index struct {
				Current string `yaml:"current"`
				Items   []struct {
					ID   string `yaml:"id"`
					Name string `yaml:"name"`
					Type string `yaml:"type"`
					URL  string `yaml:"url"`
				} `yaml:"items"`
			}
			if yaml.Unmarshal(data, &index) != nil {
				continue
			}
			for i, item := range index.Items {
				if i >= 64 {
					break
				}
				if item.Type != "remote" && item.Type != "local" {
					continue
				}
				if item.ID == "" || item.ID == "." || item.ID == ".." || filepath.Base(item.ID) != item.ID || strings.ContainsAny(item.ID, `/\\`) {
					continue
				}
				name := item.Name
				if name == "" {
					name = "已保存的配置"
				}
				add(filepath.Join("profiles", item.ID+".yaml"), "work", name, item.URL, item.ID == index.Current)
			}
		case Verge:
			// Prefer the latest generated runtime file, which includes local
			// overrides; never execute profile enhancement scripts ourselves.
			for _, file := range []string{"clash-verge.yaml", "config.yaml"} {
				if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
					add(file, "", "当前生效配置", "", true)
					break
				}
			}
			data, err := readWithin(root, "profiles.yaml")
			if err != nil {
				continue
			}
			var index struct {
				Current string `yaml:"current"`
				Items   []struct {
					UID  string `yaml:"uid"`
					Name string `yaml:"name"`
					File string `yaml:"file"`
					Type string `yaml:"type"`
					URL  string `yaml:"url"`
				} `yaml:"items"`
			}
			if yaml.Unmarshal(data, &index) != nil {
				continue
			}
			for i, item := range index.Items {
				if i >= 64 {
					break
				}
				if item.Type != "remote" && item.Type != "local" {
					continue
				}
				if item.File == "" || filepath.Base(item.File) != item.File || strings.ContainsAny(item.File, `/\\`) {
					continue
				}
				name := item.Name
				if name == "" {
					name = "已保存的配置"
				}
				add(filepath.Join("profiles", item.File), "", name, item.URL, item.UID == index.Current)
			}
		case Nyanpasu:
			// 2.x writes runtime/clash-config.yaml and keeps core settings in the
			// root clash-config.yaml, which 1.6 used as its runtime file; earlier
			// releases wrote clash-verge.yaml. Report a failure only when no
			// candidate yields nodes.
			var fallback *Config
			for _, file := range []string{filepath.Join("runtime", "clash-config.yaml"), "clash-config.yaml", "clash-verge.yaml"} {
				c, ok, _ := build(file, "", "当前生效配置", "", true)
				if !ok {
					continue
				}
				if c.Error == "" {
					out = append(out, c)
					fallback = nil
					break
				}
				if fallback == nil {
					fallback = &c
				}
			}
			if fallback != nil {
				out = append(out, *fallback)
			}
			data, err := readWithin(root, "profiles.yaml")
			if err != nil {
				continue
			}
			for _, p := range nyanpasuProfiles(data) {
				add(filepath.Join("profiles", p.file), "", p.name, p.url, p.current)
			}
		case FlClash:
			current := flclashCurrentProfile(root)
			for _, subdir := range []string{"", "profiles"} {
				files, err := listWithin(root, subdir)
				if err != nil {
					continue
				}
				count := 0
				for _, file := range files {
					name := file.Name()
					ext := strings.ToLower(filepath.Ext(name))
					if file.IsDir() || flutterInternal[strings.ToLower(name)] || (ext != ".yaml" && ext != ".yml" && ext != ".json") {
						continue
					}
					if count >= 32 {
						break
					}
					count++
					label := name
					isCurrent := subdir == "profiles" && current != "" && strings.TrimSuffix(name, filepath.Ext(name)) == current
					if subdir == "" && (name == "config.yaml" || name == "config.json" || name == "gui-config.json") {
						isCurrent = true
						if name == "config.yaml" {
							label = "当前生效配置"
						}
					}
					c, ok, _ := build(filepath.Join(subdir, name), subdir, label, "", isCurrent)
					// Other Flutter state can also be JSON. Only offer JSON files
					// with importable nodes, as plain profiles may use this format.
					if ok && (ext != ".json" || c.Error == "") {
						out = append(out, c)
					}
				}
			}
		case ClashMi:
			data, err := readWithin(root, "profiles.json")
			if err != nil {
				continue
			}
			var index struct {
				Current  string `json:"current_id"`
				Profiles []struct {
					ID     string `json:"id"`
					Remark string `json:"remark"`
					URL    string `json:"url"`
				} `json:"profiles"`
			}
			if json.Unmarshal(data, &index) != nil || len(index.Profiles) == 0 {
				continue
			}
			// Put the current profile first so the scan limit includes it.
			// Clash Mi falls back to its first entry for an unknown ID.
			for i, item := range index.Profiles {
				if item.ID == index.Current {
					copy(index.Profiles[1:i+1], index.Profiles[:i])
					index.Profiles[0] = item
					break
				}
			}
			for i, item := range index.Profiles[:min(64, len(index.Profiles))] {
				ext := strings.ToLower(filepath.Ext(item.ID))
				if filepath.Base(item.ID) != item.ID || strings.ContainsAny(item.ID, `/\\`) || (ext != ".yaml" && ext != ".yml") {
					continue
				}
				name := item.Remark
				if name == "" {
					name = "已保存的配置"
				}
				add(filepath.Join("profiles", item.ID), "", name, item.URL, i == 0)
			}
		case Surge:
			files, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			count := 0
			for _, file := range files {
				if file.IsDir() || !strings.EqualFold(filepath.Ext(file.Name()), ".conf") {
					continue
				}
				if count >= 32 {
					break
				}
				count++
				add(file.Name(), "", strings.TrimSuffix(file.Name(), filepath.Ext(file.Name())), "", file.Name() == loc.Selected)
			}
		default:
			files, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			// Reserve slots for current configs before opening the first 32
			// files. ReadDir already orders the remaining names.
			remaining := 32
			for _, current := range []bool{true, false} {
				for _, file := range files {
					if remaining == 0 {
						break
					}
					name := file.Name()
					if file.IsDir() || isCurrentPlainConfig(name) != current {
						continue
					}
					ext := strings.ToLower(filepath.Ext(name))
					if ext != ".yaml" && ext != ".yml" && ext != ".json" {
						continue
					}
					add(name, "", name, "", current)
					remaining--
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Error == "") != (out[j].Error == "") {
			return out[i].Error == ""
		}
		return out[i].Current && !out[j].Current
	})
	return out
}

func isCurrentPlainConfig(name string) bool {
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
	}
	return name == "config.yaml" || name == "config.json" || name == "gui-config.json"
}

// flutterInternal lists files Flutter plugins write into a FlClash-family data
// directory: shared_preferences_windows/linux and flutter_cache_manager.
var flutterInternal = map[string]bool{
	"shared_preferences.json": true,
	"libcachedimagedata.json": true,
}

// flclashCurrentProfile returns the currentProfileId FlClash saves, as a JSON
// string, under "flutter.config" in shared_preferences.json. The id may be a
// string or a number depending on the release; anything unexpected yields "".
func flclashCurrentProfile(root string) string {
	data, err := readWithin(root, "shared_preferences.json")
	if err != nil {
		return ""
	}
	var prefs struct {
		Config string `json:"flutter.config"`
	}
	if json.Unmarshal(data, &prefs) != nil || prefs.Config == "" {
		return ""
	}
	var config struct {
		Current json.RawMessage `json:"currentProfileId"`
	}
	if json.Unmarshal([]byte(prefs.Config), &config) != nil || len(config.Current) == 0 {
		return ""
	}
	var id string
	if json.Unmarshal(config.Current, &id) != nil {
		var n json.Number
		if json.Unmarshal(config.Current, &n) != nil {
			return ""
		}
		id = n.String()
	}
	return id
}

type nyanpasuProfile struct {
	file, name, url string
	current         bool
}

// nyanpasuProfiles reads both profiles.yaml schemas: 1.x keeps file and url on
// each item and may list several current items; 2.x nests them under
// config.source. Script, merge, transform and composition items have no
// standalone node file and are skipped.
func nyanpasuProfiles(data []byte) []nyanpasuProfile {
	var index struct {
		Current yaml.Node   `yaml:"current"`
		Items   []yaml.Node `yaml:"items"`
	}
	if yaml.Unmarshal(data, &index) != nil {
		return nil
	}
	current := map[string]bool{}
	var one string
	var many []string
	if index.Current.Decode(&one) == nil {
		current[one] = one != ""
	} else if index.Current.Decode(&many) == nil {
		for _, uid := range many {
			current[uid] = uid != ""
		}
	}
	out := []nyanpasuProfile{}
	for i, node := range index.Items {
		if i >= 64 {
			break
		}
		var item struct {
			UID    string `yaml:"uid"`
			Name   string `yaml:"name"`
			Type   string `yaml:"type"`
			File   string `yaml:"file"`
			URL    string `yaml:"url"`
			Config struct {
				Type   string `yaml:"type"`
				Source struct {
					Type    string `yaml:"type"`
					File    string `yaml:"file"`
					URL     string `yaml:"url"`
					Binding struct {
						File string `yaml:"file"`
					} `yaml:"binding"`
				} `yaml:"source"`
			} `yaml:"config"`
		}
		// Script items carry custom YAML tags such as "!script javascript".
		if node.Decode(&item) != nil {
			continue
		}
		file, remote := "", ""
		switch {
		case item.Type == "remote":
			file, remote = item.File, item.URL
		case item.Type == "local":
			file = item.File
		case item.Type == "config" && item.Config.Type == "file" && item.Config.Source.Type == "remote":
			file, remote = item.Config.Source.File, item.Config.Source.URL
		case item.Type == "config" && item.Config.Type == "file" && item.Config.Source.Type == "local":
			file = item.Config.Source.Binding.File
		default:
			continue
		}
		if file == "" || filepath.Base(file) != file || strings.ContainsAny(file, `/\\`) {
			continue
		}
		name := item.Name
		if name == "" {
			name = "已保存的配置"
		}
		out = append(out, nyanpasuProfile{file: file, name: name, url: remote, current: current[item.UID]})
	}
	return out
}

func signConfig(c *Config, identity string, key []byte, extra ...string) {
	h := sha256.Sum256([]byte(identity))
	c.SourceID = "local-" + hex.EncodeToString(h[:12])
	mac := hmac.New(sha256.New, key)
	for _, value := range []string{identity, c.Client, c.Name, c.URL, c.Warning, c.Error, fmt.Sprint(c.Current), string(c.Data)} {
		mac.Write([]byte(value))
		mac.Write([]byte{0})
	}
	for _, value := range extra {
		mac.Write([]byte(value))
		mac.Write([]byte{0})
	}
	c.ID = hex.EncodeToString(mac.Sum(nil))
}

// isAgeEncrypted inspects only the public age format header; Cage never
// decrypts client profiles or reads private keys.
func isAgeEncrypted(data []byte) bool {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if bytes.HasPrefix(trimmed, []byte("age-encryption.org/v1\n")) ||
		bytes.HasPrefix(trimmed, []byte("age-encryption.org/v1\r\n")) {
		return true
	}
	trimmed = bytes.TrimLeft(trimmed, " \t\r\n")
	return bytes.HasPrefix(trimmed, []byte("-----BEGIN AGE ENCRYPTED FILE-----\n")) ||
		bytes.HasPrefix(trimmed, []byte("-----BEGIN AGE ENCRYPTED FILE-----\r\n"))
}

// isFlenContainer only matches the four-byte "FLEN" marker; the container's
// cipher is undocumented and Cage never attempts to decode it.
func isFlenContainer(data []byte) bool {
	return bytes.HasPrefix(data, []byte("FLEN"))
}

func listWithin(root, subdir string) ([]os.DirEntry, error) {
	if subdir == "" {
		return os.ReadDir(root)
	}
	if !filepath.IsLocal(subdir) {
		return nil, errors.New("配置路径不受支持")
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := dir.Open(subdir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		return nil, errors.New("配置目录不可读取")
	}
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

func displayName(name string) string {
	name = strings.TrimSpace(name)
	for len(name) > 60 {
		r := []rune(name)
		name = string(r[:len(r)-1])
	}
	if name == "" {
		name = "本机配置"
	}
	return name
}

func readWithin(root, relative string) ([]byte, error) {
	if !filepath.IsLocal(relative) {
		return nil, errors.New("配置路径不受支持")
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := dir.Open(relative)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > managedproxy.MaxImport {
		return nil, errors.New("配置文件不可读取或超过 8 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, managedproxy.MaxImport+1))
	if err != nil || len(data) > managedproxy.MaxImport {
		return nil, errors.New("无法完整读取配置文件")
	}
	return data, nil
}

// providerPath maps a proxy-provider cache path to a path relative to root.
// Some clients, such as FlClash on Windows, record an absolute path; it is
// accepted only when it lies under root, and readWithin still rejects links
// that leave root.
func providerPath(root, providers, path string) (string, bool) {
	if filepath.IsLocal(path) {
		return filepath.Join(providers, path), true
	}
	if !filepath.IsAbs(path) {
		return "", false
	}
	if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
		return rel, true
	}
	// root has its links resolved, while the client may have recorded the
	// same directory through a link or a Windows short name.
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, filepath.Join(dir, filepath.Base(path)))
	return rel, err == nil && filepath.IsLocal(rel)
}

func nodeData(root, providers string, data []byte) ([]byte, string, error) {
	var input struct {
		DNS       yaml.Node        `yaml:"dns"`
		Proxies   []map[string]any `yaml:"proxies"`
		Payload   []map[string]any `yaml:"payload"`
		Providers map[string]struct {
			Path    string         `yaml:"path"`
			Type    string         `yaml:"type"`
			Options map[string]any `yaml:",inline"`
		} `yaml:"proxy-providers"`
	}
	if managedproxy.UnmarshalClashConfig(data, &input) != nil {
		return nil, "", errors.New("配置格式无效")
	}
	var nodeDNS []string
	if input.DNS.Kind == yaml.MappingNode {
		var dnsCfg struct {
			Servers []string `yaml:"proxy-server-nameserver"`
		}
		if input.DNS.Decode(&dnsCfg) == nil {
			nodeDNS = managedproxy.FilterNodeDNS(dnsCfg.Servers)
		}
	}
	if len(input.Proxies) == 0 {
		input.Proxies = input.Payload
	}
	missing, total := 0, len(data)
	names := make([]string, 0, len(input.Providers))
	for name := range input.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	// Preserve inline providers for the same name, filter and route checks
	// as a pasted subscription. Never copy unrelated client settings.
	inline := map[string]map[string]any{}
	cacheCount := 0
	for _, name := range names {
		provider := input.Providers[name]
		if strings.EqualFold(provider.Type, "inline") {
			entry := map[string]any{"type": "inline"}
			for key, value := range provider.Options {
				switch strings.ToLower(strings.ReplaceAll(key, "_", "-")) {
				case "payload", "override", "filter", "exclude-filter", "exclude-type":
					entry[key] = value
				}
			}
			inline[name] = entry
			continue
		}
		cacheCount++
		path, ok := providerPath(root, providers, provider.Path)
		if cacheCount > 32 || !ok {
			missing++
			continue
		}
		cached, err := readWithin(root, path)
		total += len(cached)
		if err != nil || total > managedproxy.MaxImport {
			missing++
			continue
		}
		var nodes struct {
			Proxies []map[string]any `yaml:"proxies"`
			Payload []map[string]any `yaml:"payload"`
		}
		if managedproxy.UnmarshalClashConfig(cached, &nodes) != nil {
			missing++
			continue
		}
		if len(nodes.Proxies) == 0 {
			nodes.Proxies = nodes.Payload
		}
		if len(nodes.Proxies) == 0 {
			missing++
			continue
		}
		input.Proxies = append(input.Proxies, nodes.Proxies...)
	}
	if len(input.Proxies) == 0 && len(inline) == 0 {
		var err error
		input.Proxies, err = shadowsocksNodes(data)
		if err != nil {
			return nil, "", err
		}
	}
	// Keep identical nodes found in both the runtime and provider cache once.
	seen := map[string]bool{}
	unique := []map[string]any{}
	for _, n := range input.Proxies {
		b, err := json.Marshal(n)
		if err != nil {
			return nil, "", err
		}
		if !seen[string(b)] {
			seen[string(b)] = true
			unique = append(unique, n)
		}
	}
	output := map[string]any{"proxies": unique}
	if len(inline) > 0 {
		output["proxy-providers"] = inline
	}
	if len(nodeDNS) > 0 {
		output["dns"] = map[string]any{"proxy-server-nameserver": nodeDNS}
	}
	result, err := json.Marshal(output)
	warning := ""
	if missing > 0 {
		warning = fmt.Sprintf("有 %d 份节点列表未能从本机缓存读取，这些节点不会导入。可先在原软件中更新配置，再重新检测。", missing)
	}
	return result, warning, err
}

func shadowsocksNodes(data []byte) ([]map[string]any, error) {
	type server struct {
		Server           string `json:"server"`
		Port             int    `json:"server_port"`
		Password         string `json:"password"`
		Method           string `json:"method"`
		Protocol         string `json:"protocol"`
		ProtocolParam    string `json:"protocolparam"`
		ProtocolParamAlt string `json:"protocol_param"`
		Obfs             string `json:"obfs"`
		ObfsParam        string `json:"obfsparam"`
		ObfsParamAlt     string `json:"obfs_param"`
		Remarks          string `json:"remarks"`
		RemarksBase64    string `json:"remarks_base64"`
		Plugin           string `json:"plugin"`
	}
	var config struct {
		Configs []server `json:"configs"`
	}
	if json.Unmarshal(data, &config) != nil {
		return nil, errors.New("不是受支持的节点配置")
	}
	if len(config.Configs) == 0 {
		var single server
		if json.Unmarshal(data, &single) != nil || single.Server == "" {
			return nil, errors.New("没有节点")
		}
		config.Configs = []server{single}
	}
	if len(config.Configs) > 3000 {
		return nil, errors.New("节点过多")
	}
	out := []map[string]any{}
	names := map[string]int{}
	for i, n := range config.Configs {
		if n.Server == "" || n.Port < 1 || n.Port > 65535 || n.Method == "" || n.Plugin != "" {
			return nil, errors.New("节点不完整或插件暂不支持")
		}
		name := n.Remarks
		if name == "" && n.RemarksBase64 != "" {
			if raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(n.RemarksBase64, "=")); err == nil {
				name = string(raw)
			}
		}
		if name == "" {
			name = fmt.Sprintf("节点 %d", i+1)
		}
		names[name]++
		if names[name] > 1 {
			name = fmt.Sprintf("%s (%d)", name, names[name])
		}
		node := map[string]any{"name": name, "type": "ss", "server": n.Server, "port": n.Port, "cipher": n.Method, "password": n.Password}
		if n.Protocol != "" {
			if n.Obfs == "" {
				return nil, errors.New("SSR 混淆字段缺失")
			}
			node["type"], node["protocol"], node["obfs"] = "ssr", n.Protocol, n.Obfs
			if n.ProtocolParam == "" {
				n.ProtocolParam = n.ProtocolParamAlt
			}
			if n.ObfsParam == "" {
				n.ObfsParam = n.ObfsParamAlt
			}
			node["protocol-param"], node["obfs-param"] = n.ProtocolParam, n.ObfsParam
		}
		out = append(out, node)
	}
	return out, nil
}
