# Virtual audio output and on-demand microphone input shared by guest
# applications. No hardware modules are loaded, and the PulseAudio protocol is
# Unix-socket only.
if ! command -v pulseaudio >/dev/null || ! command -v parec >/dev/null; then
  cage_apt_get update
  cage_apt_get install -y --no-install-recommends pulseaudio pulseaudio-utils
fi
# The PulseAudio package's own group for clients of a shared server.
getent group pulse-access >/dev/null || sudo groupadd --system pulse-access
sudo usermod -a -G pulse-access cage
sudo usermod -a -G pulse-access cage-browser
sudo install -d -m 0755 /etc/workbench /etc/pulse/client.conf.d
# On an older running environment PulseAudio owns the socket pathname.
# Its systemd listener takes ownership once during component migration.
if systemctl is-active --quiet audio-output.service && ! systemctl is-active --quiet audio-output.socket; then
  sudo systemctl stop audio-output.service
fi
sudo install -d -m 0750 -o cage -g pulse-access /run/audio-output
sudo tee /etc/pulse/client.conf.d/99-audio-output.conf >/dev/null <<'CLIENT'
default-server = unix:/run/audio-output/native
autospawn = no
CLIENT
sudo tee /etc/workbench/audio.pa >/dev/null <<'PULSE'
load-module module-null-sink sink_name=null rate=48000 channels=2 format=s16le
load-module module-pipe-source source_name=null_input file=/run/audio-output/input.fifo format=s16le rate=48000 channels=1
load-module module-native-protocol-unix socket=/run/audio-output/native auth-anonymous=0 auth-cookie-enabled=0 auth-group-enable=1 auth-group=pulse-access
set-default-sink null
set-default-source null_input
PULSE
sudo tee /etc/systemd/system/audio-output.socket >/dev/null <<'UNIT'
[Unit]
Description=Virtual audio listener
[Socket]
ListenStream=/run/audio-output/native
SocketUser=cage
SocketGroup=pulse-access
SocketMode=0660
RemoveOnStop=yes
UNIT
sudo tee /usr/local/libexec/audio-start >/dev/null <<'SCRIPT'
#!/bin/sh
# The redacting log runner preserves stdin. Give PulseAudio the systemd
# listener on descriptor 3 with the identity of its actual daemon process.
exec 3<&0
export LISTEN_PID=$$ LISTEN_FDS=1
exec /usr/bin/pulseaudio -n --daemonize=no --exit-idle-time=-1 --disallow-exit --disallow-module-loading --disable-shm=true --realtime=no --high-priority=no --use-pid-file=no --file=/etc/workbench/audio.pa
SCRIPT
sudo chmod 0755 /usr/local/libexec/audio-start
sudo tee /etc/systemd/system/audio-output.service >/dev/null <<'UNIT'
[Unit]
Description=Virtual audio service
Requires=audio-output.socket
[Service]
User=cage
Group=pulse-access
Environment=HOME=/home/cage
Environment=PULSE_RUNTIME_PATH=/run/audio-output/runtime
Environment=PULSE_STATE_PATH=/run/audio-output/state
RuntimeDirectory=audio-output
RuntimeDirectoryMode=0750
RuntimeDirectoryPreserve=yes
StandardInput=socket
StandardOutput=journal
ExecStartPre=-/usr/bin/rm -f /run/audio-output/input.fifo
ExecStart=/usr/local/libexec/service-log /usr/local/libexec/audio-start
ExecStartPost=/bin/sh -c 'for i in $(seq 1 50); do [ -p /run/audio-output/input.fifo ] && chmod 0600 /run/audio-output/input.fifo && exit 0; sleep .1; done; exit 0'
LogNamespace=services
Restart=on-failure
RestartSec=1
TimeoutStopSec=5
NoNewPrivileges=true
UNIT
sudo chmod 0644 /etc/workbench/audio.pa /etc/pulse/client.conf.d/99-audio-output.conf /etc/systemd/system/audio-output.socket /etc/systemd/system/audio-output.service
sudo systemctl daemon-reload
sudo systemctl reset-failed audio-output.service audio-output.socket 2>/dev/null || true
sudo systemctl start audio-output.socket
