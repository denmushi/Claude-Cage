// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

type failingStartDriver struct {
	driver.Driver
	err error
}

func (d failingStartDriver) Start(context.Context) (chan error, error) { return nil, d.err }

// The start command reads why the host agent ended from its last event:
// a driver that cannot start the VM puts its error there (Claude-Cage #1653).
func TestRunReportsWhyItExitedInTheExitingEvent(t *testing.T) {
	var buf bytes.Buffer
	disabled := false
	cause := errors.New(`expected the format of "disk" to be one of [raw asif], got "qcow2"`)
	a := &HostAgent{
		eventEnc:   json.NewEncoder(&buf),
		instConfig: &limatype.LimaYAML{HostResolver: limatype.HostResolver{Enabled: &disabled}},
		driver:     failingStartDriver{err: cause},
	}
	assert.ErrorIs(t, a.Run(t.Context()), cause)
	var ev events.Event
	assert.NilError(t, json.Unmarshal(buf.Bytes(), &ev))
	assert.Assert(t, ev.Status.Exiting)
	assert.DeepEqual(t, ev.Status.Errors, []string{cause.Error()})
}
