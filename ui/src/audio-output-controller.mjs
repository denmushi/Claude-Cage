import { audioRetryDelay, stableConnectionMs } from "./audio-retry.mjs";

function silentPacket(data) {
  const bytes = new Uint8Array(data);
  for (let i = 0; i < bytes.length; i++) if (bytes[i] !== 0) return false;
  return true;
}

export class AudioOutput {
  constructor(onState, onError, deps) {
    this.deps = {
      AudioContext: globalThis.AudioContext,
      AudioWorkletNode: globalThis.AudioWorkletNode,
      WebSocket: globalThis.WebSocket,
      now: () => performance.now(),
      setTimeout: (fn, ms) => setTimeout(fn, ms),
      clearTimeout: timer => clearTimeout(timer),
      ...deps,
    };
    this.visible = true;
    this.failures = 0;
    this.sleeping = false;
    this.onState = onState;
    this.onError = onError;
    this.active = false;
    this.volume = 1;
    this.generation = 0;
  }
  setVisible(visible) {
    // Keep healthy streams playing in the background. Only new attempts wait.
    this.visible = visible;
    if (visible) this.activate();
  }
  setActive(active) {
    if (this.active === active) return;
    this.active = active;
    if (active) this.activate();
    else {
      this.disconnect();
      this.failures = 0;
      this.sleeping = false;
      this.context?.suspend().catch(() => {});
      this.onState("idle");
      this.onError("");
    }
  }
  setVolume(value) {
    this.volume = value;
    if (this.gain) this.gain.gain.value = value;
  }
  activate() {
    if (this.disposed || !this.active || !this.visible || this.retry != null) return;
    if (this.sleeping || this.context?.state === "running") {
      this.connect();
      return;
    }
    try {
      if (!this.context) {
        this.context = new this.deps.AudioContext({ latencyHint: "interactive" });
        this.context.onstatechange = () => {
          if (this.disposed || !this.active || this.sleeping || this.retry != null) return;
          if (this.context.state === "running") this.connect();
          else { this.disconnect(); this.onState("blocked"); }
        };
      }
      // Call resume directly from the pointer/key handler, before awaiting any
      // API request, so all three platform WebViews retain the user gesture.
      const resume = this.context.resume();
      if (this.context.state !== "running") this.onState("blocked");
      void resume.then(() => {
        if (this.context.state === "running") this.connect();
      }).catch(() => this.onState("blocked"));
    } catch { this.onState("unsupported"); }
  }
  disconnect() {
    this.generation++;
    this.deps.clearTimeout(this.retry);
    this.retry = null;
    this.opening = false;
    const socket = this.socket;
    this.socket = null;
    if (socket) { socket.onclose = null; socket.close(); }
    this.node?.port.postMessage("reset");
  }
  async prepare() {
    if (!this.preparing) {
      this.preparing = this.context.audioWorklet.addModule(this.deps.workletURL).then(() => {
        if (this.disposed) return;
        this.node = new this.deps.AudioWorkletNode(this.context, "cage-audio", { numberOfInputs: 0, numberOfOutputs: 1, outputChannelCount: [2] });
        this.gain = this.context.createGain();
        this.gain.gain.value = this.volume;
        this.node.connect(this.gain).connect(this.context.destination);
      }).catch(error => { this.preparing = null; throw error; });
    }
    return this.preparing;
  }
  async connect() {
    if (!this.active || this.disposed || !this.visible || this.retry != null || this.socket || this.opening) return;
    if (!this.sleeping && this.context.state !== "running") return;
    this.opening = true;
    const generation = this.generation;
    const live = () => this.active && !this.disposed && generation === this.generation;
    this.onState("connecting");
    const reconnect = () => {
      if (!live()) return;
      this.disconnect();
      this.sleep();
      this.onState("disconnected");
      this.retry = this.deps.setTimeout(() => {
        this.retry = null;
        this.activate();
      }, audioRetryDelay(this.failures++));
    };
    try {
      await this.prepare();
      if (!live()) return;
      const format = await this.deps.api("/audio");
      if (!live()) return;
      if (format.format !== "s16le" || format.sample_rate !== 48000 || format.channels !== 2) throw new Error("声音格式不兼容");
      this.onError("");
      const socket = new this.deps.WebSocket(this.deps.socketURL("/audio?silence=compact"));
      socket.binaryType = "arraybuffer";
      this.socket = socket;
      const opened = this.deps.now();
      let confirmed = false;
      let silentSince = null;
      socket.onmessage = ({ data }) => {
        if (!live()) return;
        if (typeof data === "string") {
          try {
            const header = JSON.parse(data);
            confirmed = header.format === "s16le" && header.sample_rate === 48000 && header.channels === 2;
          } catch { confirmed = false; }
          if (!confirmed) socket.close();
          else if (this.sleeping) this.onState("idle");
        } else if (confirmed) {
          // Only all-zero PCM is silence. Keep short gaps in the playback
          // buffer, and keep listening while idle to retain the first sample.
          if (silentPacket(data)) {
            if (this.sleeping) return;
            silentSince ??= this.deps.now();
            if (this.deps.now() - silentSince >= 1000) {
              this.node.port.postMessage("reset");
              this.sleep();
              this.onState("idle");
              return;
            }
          } else {
            silentSince = null;
            if (this.sleeping) {
              this.sleeping = false;
              this.context.resume().catch(() => { if (live()) this.onState("blocked"); });
            }
          }
          this.onState("playing");
          this.node.port.postMessage(data, [data]);
        }
      };
      socket.onclose = () => {
        if (confirmed && this.deps.now() - opened >= stableConnectionMs) this.failures = 0;
        reconnect();
      };
      socket.onerror = () => socket.close();
      this.opening = false;
    } catch (error) {
      if (live()) this.onError(error.message || "声音连接未能建立，请重试");
      reconnect();
    }
  }
  sleep() {
    if (this.sleeping) return;
    this.sleeping = true;
    this.context.suspend().catch(() => {});
  }
  close() {
    this.disposed = true;
    this.disconnect();
    this.node?.disconnect();
    this.gain?.disconnect();
    this.context?.close().catch(() => {});
  }
}
