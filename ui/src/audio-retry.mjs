// A successful handshake followed by immediate disconnection can still mean
// the guest audio process failed to start.
export const stableConnectionMs = 10000;
export const reconnectDelayMs = 2500;

export function audioRetryDelay(failures, base = reconnectDelayMs) {
  return Math.min(base * 2 ** Math.min(failures, 5), 60000);
}
