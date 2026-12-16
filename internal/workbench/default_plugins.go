package workbench

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

// defaultPluginsFile records which bundled default plugins were deployed,
// upgraded, or explicitly dismissed (uninstalled) by the user. It belongs to
// the user's personal profile and is preserved across app updates and reinstalls.
const defaultPluginsFile = "default-plugins.json"

type defaultPluginRecord struct {
	InstalledVersion string `json:"installed_version,omitempty"`
	DeployedSHA256   string `json:"deployed_sha256,omitempty"`
	Dismissed        bool   `json:"dismissed,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

type defaultPluginsData struct {
	Version int                            `json:"version"`
	Plugins map[string]defaultPluginRecord `json:"plugins"`
}

// hostDefaultPluginView describes a bundled default plugin that the user
// uninstalled and can restore with one click from the plugins page.
type hostDefaultPluginView struct {
	Name        string                              `json:"name"`
	DisplayName string                              `json:"display_name,omitempty"`
	Version     string                              `json:"version"`
	Description string                              `json:"description,omitempty"`
	I18n        map[string]hostbridge.LocalizedText `json:"i18n,omitempty"`
	Kind        string                              `json:"kind,omitempty"`
	Permissions []string                            `json:"permissions"`
	Categories  []string                            `json:"categories,omitempty"`
	Contributes *hostContributesView                `json:"contributes,omitempty"`
	Supported   bool                                `json:"supported"`
}

// defaultPlugins deploys the plugins that ship with the application into a
// profile and keeps the record of what it deployed, upgraded or was told to
// leave out. It has a lock of its own and asks the rest of the workbench for
// three things, each a function, so it can run on a folder with no Server.
type defaultPlugins struct {
	once sync.Once
	// Serializes reading and writing the record file.
	mu sync.Mutex
	// Whether this workbench deploys plugins at all: a client of another
	// computer's workbench does not.
	deploys bool
	// The record file.
	file string
	// The folder plugins are installed in.
	dir string
	// Moves an installed plugin aside before it is replaced, and says where.
	setAside func(name string) (string, error)
	// Stops the running plugins before one of them is replaced.
	stopTools func()
	// Records that the user has a plugin turned on.
	recordOn func(name string, on bool) error
}

// bundledPlugins returns the Server's default plugins. Servers are also made
// as plain values, so the service is set up on first use.
func (s *Server) bundledPlugins() *defaultPlugins {
	s.defaultPlugins.once.Do(func() {
		d := &s.defaultPlugins
		d.deploys = !s.clientOnly && s.profile != ""
		d.file, d.dir = filepath.Join(s.profile, defaultPluginsFile), s.hostPluginDir()
		d.setAside, d.stopTools, d.recordOn = s.setAsideHostPlugin, s.closeHostTools, s.recordHostPluginOn
	})
	return &s.defaultPlugins
}

func (d *defaultPlugins) readLocked() map[string]defaultPluginRecord {
	records := map[string]defaultPluginRecord{}
	raw, err := os.ReadFile(d.file)
	if err != nil {
		return records
	}
	var parsed defaultPluginsData
	if json.Unmarshal(raw, &parsed) == nil && parsed.Plugins != nil {
		records = parsed.Plugins
	}
	return records
}

// defaultPluginsUnreadableLocked reports a record file that exists but cannot
// be understood. Treating it as empty would reinstall plugins the user
// removed and then write over what the file still holds.
func (d *defaultPlugins) unreadableLocked() bool {
	raw, err := os.ReadFile(d.file)
	if err != nil {
		return !os.IsNotExist(err)
	}
	var parsed defaultPluginsData
	return json.Unmarshal(raw, &parsed) != nil
}

// defaultPluginDismissed reports a bundled plugin the user uninstalled.
func (d *defaultPlugins) dismissed(name string) bool {
	if _, ok := hostbridge.DefaultPluginByName(name); !ok {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.readLocked()[name].Dismissed
}

func (d *defaultPlugins) writeLocked(records map[string]defaultPluginRecord) error {
	return writePrivate(d.file, defaultPluginsData{
		Version: 1,
		Plugins: records,
	})
}

// ensureDefaultPlugins deploys bundled default plugins that have not been
// dismissed by the user, and seamlessly upgrades unmodified default plugins
// when the application ships a newer version.
func (d *defaultPlugins) ensure() {
	if !d.deploys {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.unreadableLocked() {
		diagnostics.Log("warn", "host-tools", "default-plugins.json cannot be read; bundled plugins are left as they are")
		return
	}
	records := d.readLocked()
	changed := false
	dir := d.dir
	now := time.Now().UTC().Format(time.RFC3339)

	for _, bundled := range hostbridge.DefaultPlugins() {
		name := bundled.Manifest.Name
		if !bundled.Manifest.Supported() || bundled.Manifest.Unavailable(version.Version, true) != "" {
			continue
		}
		rec := records[name]
		if rec.Dismissed {
			continue
		}
		target := filepath.Join(dir, name)
		_, statErr := os.Lstat(target)
		if os.IsNotExist(statErr) {
			digest, err := hostbridge.InstallDefaultPlugin(name, dir)
			if err != nil {
				diagnostics.Log("warn", "host-tools", fmt.Sprintf("default plugin %s install error=%v", name, err))
				continue
			}
			records[name] = defaultPluginRecord{
				InstalledVersion: bundled.Manifest.Version,
				DeployedSHA256:   digest,
				Dismissed:        false,
				UpdatedAt:        now,
			}
			changed = true
			continue
		}
		if statErr != nil {
			continue
		}

		// Target folder already exists.
		if rec.InstalledVersion == "" {
			// User already had a folder with the same name before default tracking existed;
			// never overwrite it silently, just track it without a deployed digest.
			manifest, err := hostbridge.LoadManifest(target)
			ver := ""
			if err == nil {
				ver = manifest.Version
			}
			records[name] = defaultPluginRecord{
				InstalledVersion: ver,
				Dismissed:        false,
				UpdatedAt:        now,
			}
			changed = true
			continue
		}

		cmp, ok := hostbridge.CompareVersions(bundled.Manifest.Version, rec.InstalledVersion)
		if !ok || cmp <= 0 || rec.DeployedSHA256 == "" {
			continue
		}
		// Only auto-upgrade when the user has not edited the plugin locally.
		currentDigest, err := hostbridge.PluginDigest(target, name)
		if err != nil || currentDigest != rec.DeployedSHA256 {
			continue
		}
		aside, err := d.setAside(name)
		if err != nil {
			diagnostics.Log("warn", "host-tools", fmt.Sprintf("default plugin %s set-aside error=%v", name, err))
			continue
		}
		digest, err := hostbridge.InstallDefaultPlugin(name, dir)
		if err != nil {
			_ = os.Rename(aside, target)
			diagnostics.Log("warn", "host-tools", fmt.Sprintf("default plugin %s upgrade error=%v", name, err))
			continue
		}
		records[name] = defaultPluginRecord{
			InstalledVersion: bundled.Manifest.Version,
			DeployedSHA256:   digest,
			Dismissed:        false,
			UpdatedAt:        now,
		}
		changed = true
	}

	if changed {
		if err := d.writeLocked(records); err != nil {
			diagnostics.Log("warn", "host-tools", fmt.Sprintf("write default-plugins.json error=%v", err))
		}
	}
}

func (d *defaultPlugins) markDismissed(name string, dismissed bool) {
	if _, ok := hostbridge.DefaultPluginByName(name); !ok {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	records := d.readLocked()
	rec := records[name]
	rec.Dismissed = dismissed
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	records[name] = rec
	if err := d.writeLocked(records); err != nil {
		diagnostics.Log("warn", "host-tools", fmt.Sprintf("update default-plugins.json error=%v", err))
	}
}

// restoreDefaultPlugin reinstalls (or updates, with replace=true) a bundled
// default plugin and clears its dismissed flag.
func (d *defaultPlugins) restore(name string, replace bool) error {
	bundled, ok := hostbridge.DefaultPluginByName(name)
	if !ok {
		return errors.New("没有找到这个默认插件")
	}
	if !bundled.Manifest.Supported() {
		return errors.New("这个插件不支持此系统")
	}
	if bundled.Manifest.Unavailable(version.Version, true) != "" {
		return errors.New("需要更新 Cage 才能安装这个插件")
	}

	dir := d.dir
	target := filepath.Join(dir, name)
	aside := ""
	if _, err := os.Lstat(target); err == nil {
		if !replace {
			return errors.New("这个插件已经安装")
		}
		d.stopTools()
		if aside, err = d.setAside(name); err != nil {
			return err
		}
	}

	digest, err := hostbridge.InstallDefaultPlugin(name, dir)
	if err != nil {
		if aside != "" {
			_ = os.Rename(aside, target)
		}
		return err
	}

	d.mu.Lock()
	records := d.readLocked()
	records[name] = defaultPluginRecord{
		InstalledVersion: bundled.Manifest.Version,
		DeployedSHA256:   digest,
		Dismissed:        false,
		UpdatedAt:        time.Now().UTC().Format(time.RFC3339),
	}
	writeErr := d.writeLocked(records)
	d.mu.Unlock()
	if writeErr != nil {
		diagnostics.Log("warn", "host-tools", fmt.Sprintf("write default-plugins.json error=%v", writeErr))
	}
	_ = d.recordOn(name, true)
	return nil
}

func defaultPluginUpdateVersion(name, installedVersion string) string {
	bundled, ok := hostbridge.DefaultPluginByName(name)
	if !ok {
		return ""
	}
	if installedVersion == "" {
		return bundled.Manifest.Version
	}
	if cmp, valid := hostbridge.CompareVersions(bundled.Manifest.Version, installedVersion); valid && cmp > 0 {
		return bundled.Manifest.Version
	}
	return ""
}

func (d *defaultPlugins) dismissedViews(installedNames []string) []hostDefaultPluginView {
	d.mu.Lock()
	records := d.readLocked()
	d.mu.Unlock()

	var out []hostDefaultPluginView
	for _, bundled := range hostbridge.DefaultPlugins() {
		name := bundled.Manifest.Name
		if slices.Contains(installedNames, name) {
			continue
		}
		if !records[name].Dismissed {
			continue
		}
		unavailable := bundled.Manifest.Unavailable(version.Version, true)
		out = append(out, hostDefaultPluginView{
			Name:        name,
			DisplayName: bundled.Manifest.DisplayName,
			Version:     bundled.Manifest.Version,
			Description: bundled.Manifest.Description,
			I18n:        bundled.I18n,
			Kind:        bundled.Manifest.Kind,
			Permissions: bundled.Manifest.Permissions,
			Categories:  hostbridge.ShownCategories(bundled.Manifest.Categories),
			Contributes: hostContributes(bundled.Manifest.Contributes),
			Supported:   bundled.Manifest.Supported() && unavailable == "",
		})
	}
	return out
}
