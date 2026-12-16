# Pause the legacy web viewer while publishing its static modules. A listening
# activation socket could otherwise start the viewer again during an update.
for unit in browser-web-viewer.socket browser-web-viewer.service; do
  if systemctl is-active --quiet "$unit"; then sudo systemctl stop "$unit"; fi
done
# gnome-keyring and gdbus (libglib2.0-bin) unlock the keyring of an account's
# standalone browser, which runs without Claude Desktop installed (#1509).
if ! command -v ip >/dev/null || ! test -x /usr/sbin/iptables || ! command -v Xtigervnc >/dev/null || ! command -v openbox >/dev/null || ! command -v xrandr >/dev/null || ! command -v xdotool >/dev/null || ! command -v ibus-daemon >/dev/null || ! command -v gnome-keyring-daemon >/dev/null || ! command -v gdbus >/dev/null || ! /usr/bin/python3 -c 'import gi; gi.require_version("IBus", "1.0"); gi.require_version("Gtk", "3.0")' 2>/dev/null; then
  # APT can reuse an empty Packages file after an InRelease cache hit, and
  # cloud guest images ship with an empty /var/lib/apt/lists. Clear empty
  # package indexes under APT's lists lock and refresh them before installing.
  cage_apt_get update
  cage_apt_get install -y --no-install-recommends tigervnc-standalone-server tigervnc-tools openbox x11-xserver-utils xdotool libgtk-3-0 ibus ibus-gtk3 gir1.2-ibus-1.0 gir1.2-gtk-3.0 python3-gi python3-xlib xsettingsd iproute2 iptables gnome-keyring libglib2.0-bin
fi
sudo install -d -m 0755 /usr/local/share
cage_novnc_root=/usr/share/novnc
sudo install -d -m 0755 /etc/workbench /usr/local/lib
# New website passwords belong to the host vault. Keep existing browser data.
cage_browser_policy_dir=/etc/chromium/policies/managed
sudo install -d -m 0755 "$cage_browser_policy_dir"
printf '%s\n' '{"PasswordManagerEnabled":false}' | sudo tee "$cage_browser_policy_dir/password-manager.json" >/dev/null
sudo chmod 0644 "$cage_browser_policy_dir/password-manager.json"
# The launch flags are intentional; the unsupported-flag bar only misleads.
printf '%s\n' '{"CommandLineFlagSecurityWarningsEnabled":false}' | sudo tee "$cage_browser_policy_dir/command-line-warnings.json" >/dev/null
sudo chmod 0644 "$cage_browser_policy_dir/command-line-warnings.json"
# Resolve Tailscale application links in the workbench browser's user session.
if ! command -v xdg-mime >/dev/null; then
  cage_apt_get update
  cage_apt_get install -y --no-install-recommends xdg-utils
fi
sudo install -d -m 0755 /usr/local/share/applications
printf '%s\n' '[Desktop Entry]' 'Type=Application' 'Name=Tailscale' 'NoDisplay=true' 'Exec=/usr/local/bin/xdg-open %u' 'MimeType=x-scheme-handler/tailscale;' | sudo tee /usr/local/share/applications/tailnet-login.desktop >/dev/null
sudo -H -u cage-browser sh -ec 'mkdir -p "${XDG_CONFIG_HOME:-$HOME/.config}"'
sudo -H -u cage-browser xdg-mime default tailnet-login.desktop x-scheme-handler/tailscale
sudo tee /usr/local/libexec/editor-start >/dev/null <<'SCRIPT'
#!/bin/sh
set -eu
workspace=$(cat /home/cage/.config/workbench/editor-workspace)
exec /usr/bin/code-server --socket /run/code-server/desktop/http.sock --config /home/cage/.config/workbench/code-server.yaml --disable-telemetry --disable-update-check --disable-workspace-trust --disable-proxy "$workspace"
SCRIPT
sudo chmod 0755 /usr/local/libexec/editor-start
sudo tee /etc/systemd/system/code-editor.service >/dev/null <<'UNIT'
[Unit]
Description=Code editor
[Service]
User=cage
WorkingDirectory=/home/cage
Environment=HOME=/home/cage
EnvironmentFile=/etc/workbench/environment
RuntimeDirectory=code-server/desktop
RuntimeDirectoryMode=0700
ExecStart=/usr/local/libexec/service-log /usr/local/libexec/editor-start
TimeoutStartSec=15
ExecStartPost=/bin/sh -c 'until curl -fsS --noproxy "*" --max-time 1 --unix-socket /run/code-server/desktop/http.sock http://localhost/healthz >/dev/null 2>&1; do sleep .1; done'
LogNamespace=services
Restart=on-failure
RestartSec=2
TimeoutStopSec=15
UNIT
# Older code-server builds support a Unix socket but do not accept an
# inherited listener. PID 1 queues first connections until the editor is ready.
sudo tee /etc/systemd/system/code-editor.socket >/dev/null <<'UNIT'
[Unit]
Description=File editor listener
[Socket]
ListenStream=127.0.0.1:18080
Service=code-editor-forward.service
UNIT
sudo tee /etc/systemd/system/code-editor-forward.service >/dev/null <<'UNIT'
[Unit]
Description=File editor connection
Requires=code-editor.service
After=code-editor.service
[Service]
User=cage
ExecStart=/usr/lib/systemd/systemd-socket-proxyd /run/code-server/desktop/http.sock
NoNewPrivileges=true
UNIT
printf 'cage-browser ALL=(root) NOPASSWD: /usr/bin/systemctl restart code-editor.service\n' | sudo tee /etc/sudoers.d/editor-restart >/dev/null
sudo chmod 0440 /etc/sudoers.d/editor-restart
# Every shell, and every program that reads a login shell's environment,
# takes only the standard time and locale settings from the service
# environment. Values the services use internally stay with those services.
sudo tee /etc/profile.d/workbench.sh >/dev/null <<'SCRIPT'
if [ -r /etc/workbench/environment ]; then
  while IFS='=' read -r env_key env_value || [ -n "$env_key" ]; do
    case $env_key in
      TZ|LANG|LC_ALL) export "$env_key=$env_value" ;;
    esac
  done < /etc/workbench/environment
  unset env_key env_value
fi
# PulseAudio clients find the shared server in the system client configuration.
if [ "${PULSE_SERVER:-}" = unix:/run/audio-output/native ]; then
  unset PULSE_SERVER
fi
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY FTP_PROXY NO_PROXY http_proxy https_proxy all_proxy ftp_proxy no_proxy
# Keep a browser opener handed down by the launcher.
if [ -z "${BROWSER:-}" ]; then
  export BROWSER=/usr/local/bin/xdg-open
fi
SCRIPT
if ! grep -q '/etc/profile.d/workbench.sh' /etc/zsh/zshenv; then
  echo '. /etc/profile.d/workbench.sh' | sudo tee -a /etc/zsh/zshenv >/dev/null
fi
sudo tee /etc/systemd/system/browser-display.service >/dev/null <<'UNIT'
[Unit]
Description=Virtual browser display
Wants=display-governor.service
[Service]
User=cage-browser
ExecStartPre=/usr/bin/rm -f /home/cage-browser/.vnc/display.sock
ExecStart=/usr/local/libexec/service-log /usr/bin/Xtigervnc :77 -geometry 2880x1800 -depth 24 -rfbport 15900 -localhost -nolisten tcp -SecurityTypes VncAuth -PasswordFile /home/cage-browser/.vnc/passwd -AlwaysShared
LogNamespace=services
Restart=on-failure
UNIT
sudo tee /etc/workbench/openbox.xml >/dev/null <<'WINDOW_CONFIG'
<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc">
<focus><focusNew>yes</focusNew><followMouse>no</followMouse></focus>
<desktops><number>1</number></desktops>
<keyboard></keyboard><mouse></mouse>
<applications><application type="normal"><decor>no</decor><maximized>yes</maximized></application></applications>
</openbox_config>
WINDOW_CONFIG
sudo tee /etc/systemd/system/browser-window-manager.service >/dev/null <<'UNIT'
[Unit]
Description=Browser window geometry and focus (no desktop shell)
Requires=browser-display.service
After=browser-display.service
[Service]
User=cage-browser
Environment=DISPLAY=:77
ExecStart=/usr/local/libexec/service-log /usr/bin/openbox --config-file /etc/workbench/openbox.xml
LogNamespace=services
Restart=on-failure
UNIT
sudo tee /etc/systemd/system/browser-session.service >/dev/null <<'UNIT'
[Unit]
Description=Persistent browser
Requires=browser-display.service browser-window-manager.service
After=browser-display.service browser-window-manager.service
[Service]
User=cage-browser
Environment=DISPLAY=:77
EnvironmentFile=/etc/workbench/environment
EnvironmentFile=-/etc/workbench/browser.env
ExecStart=/usr/local/libexec/service-log /usr/local/libexec/input-session /usr/bin/node /usr/local/lib/browser-agent.mjs
LogNamespace=services
# Let the controller close Chromium and flush its tabs and profile before
# systemd terminates any remaining child processes.
KillMode=mixed
Restart=on-failure
RestartSec=2
UNIT
# Starts, restarts and stops with the display it paces. The display only
# wants it: a guest without python3-xlib keeps its full refresh rate.
sudo tee /etc/systemd/system/display-governor.service >/dev/null <<'UNIT'
[Unit]
Description=Browser display pacing
PartOf=browser-display.service
After=browser-display.service
[Service]
User=cage-browser
Environment=DISPLAY=:77
# The browser controller reports here the scrolling it delivers to a page.
Environment=DISPLAY_ACTIVITY_SOCKET=/home/cage-browser/.cache/display/activity.sock
ExecStart=/usr/local/libexec/service-log /usr/local/libexec/display-governor
LogNamespace=services
Restart=on-failure
RestartSec=5
UNIT
sudo tee /etc/systemd/system/browser-web-viewer.service >/dev/null <<'UNIT'
[Unit]
Description=Browser web access
Requires=browser-display.service browser-web-viewer.socket
After=browser-display.service
[Service]
User=cage-browser
StandardInput=socket
StandardOutput=journal
ExecStart=/usr/local/libexec/service-log /usr/bin/websockify --inetd --web=/usr/share/novnc 127.0.0.1:15900
LogNamespace=services
Restart=on-failure
UNIT
sudo tee /etc/systemd/system/browser-web-viewer.socket >/dev/null <<'UNIT'
[Unit]
Description=Browser web viewer listener
[Socket]
ListenStream=127.0.0.1:16080
UNIT
sudo systemctl daemon-reload

if ! grep -q 'WORKBENCH_TERMINAL_PROMPT' /home/cage/.bashrc; then
  sudo tee -a /home/cage/.bashrc >/dev/null <<'PROMPT'
# WORKBENCH_TERMINAL_PROMPT
if [ "${WORKBENCH_TERMINAL:-}" = 1 ]; then
  PS1='\[\e[32m\]\u\[\e[0m\]:\[\e[34m\]\W\[\e[0m\]\$ '
fi
PROMPT
fi
