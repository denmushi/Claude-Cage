// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"testing"
)

// syncTimeOnce must never tear down or create the guest-agent client:
// on Windows QEMU, closing a busy virtserialport client kills active VNC
// tunnels and desyncs HTTP/2 framing on the guest serial device.
func TestSyncTimeOnceSkipsWhenClientNotReady(t *testing.T) {
	a := &HostAgent{}
	// With no driver configured, getOrCreateClient would panic on a.driver.
	// Using getClient() returns nil safely without mutating client state.
	a.syncTimeOnce(context.Background())
	if a.getClient() != nil {
		t.Fatal("syncTimeOnce unexpectedly created a guest agent client")
	}
}
