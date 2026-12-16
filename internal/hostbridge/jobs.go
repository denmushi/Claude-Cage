package hostbridge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxRunningJobs bounds what a caller can leave running at once.
	maxRunningJobs = 8
	// keptJobs is how many finished jobs stay readable.
	keptJobs = 32
)

// Jobs are the commands running in the background, shared by every session
// of a Bridge. Close ends those still running.
type Jobs struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	next  int
	jobs  map[string]*job
	order []string
}

type job struct {
	output *jobBuffer
	cancel context.CancelFunc
	done   chan struct{}
	// result and err are set before done closes.
	result commandOutput
	err    error
}

// jobBuffer keeps both a head/tail summary (for offset == 0 snapshots) and a
// rolling tail ring buffer (for incremental offset-based polling of long jobs).
type jobBuffer struct {
	mu      sync.Mutex
	summary cappedBuffer
	ring    []byte
	ringMax int
	total   int
}

func newJobBuffer() *jobBuffer {
	return &jobBuffer{
		summary: cappedBuffer{limit: commandOutputLimit},
		ringMax: jobRingBufferLimit,
	}
}

func (b *jobBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = b.summary.Write(p)
	b.total += len(p)
	if len(p) >= b.ringMax {
		b.ring = append(b.ring[:0], p[len(p)-b.ringMax:]...)
		return len(p), nil
	}
	b.ring = append(b.ring, p...)
	if over := len(b.ring) - b.ringMax; over > 0 {
		b.ring = append(b.ring[:0], b.ring[over:]...)
	}
	return len(p), nil
}

func (b *jobBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.summary.String()
}

func (b *jobBuffer) truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.summary.truncated()
}

func (b *jobBuffer) snapshot() (output string, truncated bool, nextOffset int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.summary.String(), b.summary.truncated(), b.total
}

// readFrom returns up to maxChunk bytes starting at byte offset (clamped to the
// retained ring window if older bytes were evicted).
func (b *jobBuffer) readFrom(offset, maxChunk int) (chunk string, nextOffset, skipped int, truncated bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	base := b.total - len(b.ring)
	if offset < base {
		skipped = base - offset
		offset = base
	}
	if offset >= b.total {
		return "", b.total, skipped, skipped > 0
	}
	start := offset - base
	avail := b.ring[start:]
	if maxChunk > 0 && len(avail) > maxChunk {
		avail = avail[:maxChunk]
		truncated = true
	}
	return string(avail), offset + len(avail), skipped, truncated || skipped > 0
}

// NewJobs returns an empty set of background commands.
func NewJobs() *Jobs {
	ctx, cancel := context.WithCancel(context.Background())
	return &Jobs{ctx: ctx, cancel: cancel, jobs: map[string]*job{}}
}

// Close ends every running command and waits for them.
func (j *Jobs) Close() {
	j.cancel()
	j.mu.Lock()
	jobs := make([]*job, 0, len(j.jobs))
	for _, each := range j.jobs {
		jobs = append(jobs, each)
	}
	j.mu.Unlock()
	for _, each := range jobs {
		<-each.done
	}
}

func (j *Jobs) start(command, shell, dir, stdin string, extraEnv map[string]string, timeout time.Duration) (commandOutput, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.ctx.Err() != nil {
		return commandOutput{}, errors.New("background commands have stopped")
	}
	running := 0
	for _, each := range j.jobs {
		select {
		case <-each.done:
		default:
			running++
		}
	}
	if running >= maxRunningJobs {
		return commandOutput{}, fmt.Errorf("%d background commands are already running; wait for one or stop it", running)
	}
	j.next++
	id := fmt.Sprintf("job-%d", j.next)
	ctx, cancel := context.WithCancel(j.ctx)
	started := &job{output: newJobBuffer(), cancel: cancel, done: make(chan struct{})}
	j.jobs[id] = started
	j.order = append(j.order, id)
	// Forget the oldest finished jobs beyond what is kept.
	for len(j.order) > keptJobs {
		dropped := false
		for i, old := range j.order {
			select {
			case <-j.jobs[old].done:
				delete(j.jobs, old)
				j.order = append(j.order[:i], j.order[i+1:]...)
				dropped = true
			default:
				continue
			}
			break
		}
		if !dropped {
			break
		}
	}
	go func() {
		defer close(started.done)
		defer cancel()
		started.result, started.err = execute(ctx, command, shell, dir, stdin, extraEnv, timeout, started.output)
	}()
	return commandOutput{Job: id, Running: true}, nil
}

type jobInput struct {
	Job    string `json:"job" jsonschema:"the job id returned by run_command"`
	Stop   bool   `json:"stop,omitempty" jsonschema:"end the command if it is still running"`
	Wait   int    `json:"wait_seconds,omitempty" jsonschema:"wait up to this many seconds for the command to finish before answering; at most 50"`
	Offset int    `json:"offset,omitempty" jsonschema:"byte offset to read new output incrementally from next_offset; omit or pass 0 for a full summary snapshot"`
}

func (j *Jobs) register(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "command_job",
		Description: "Read the output so far and the state of a background command started with run_command, optionally waiting briefly for it to finish, reading incrementally from offset, or stopping it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jobInput) (*mcp.CallToolResult, commandOutput, error) {
		out, err := j.read(ctx, in)
		return nil, out, err
	})
}

func (j *Jobs) read(ctx context.Context, in jobInput) (commandOutput, error) {
	if in.Offset < 0 {
		return commandOutput{}, errors.New("offset must be non-negative")
	}
	j.mu.Lock()
	found := j.jobs[in.Job]
	j.mu.Unlock()
	if found == nil {
		return commandOutput{}, fmt.Errorf("no background command %q; finished ones are kept only for a while", in.Job)
	}
	if in.Stop {
		found.cancel()
		<-found.done
	} else if in.Wait > 0 {
		timer := time.NewTimer(time.Duration(min(in.Wait, 50)) * time.Second)
		defer timer.Stop()
		select {
		case <-found.done:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	populateOutput := func(res *commandOutput) {
		if in.Offset > 0 {
			chunk, next, skipped, trunc := found.output.readFrom(in.Offset, commandOutputLimit)
			res.Output = chunk
			res.NextOffset = next
			res.SkippedBytes = skipped
			res.Truncated = trunc
			return
		}
		snap, trunc, next := found.output.snapshot()
		res.Output = snap
		res.Truncated = trunc
		res.NextOffset = next
	}
	select {
	case <-found.done:
		result := found.result
		result.Job = in.Job
		if found.err == nil {
			populateOutput(&result)
		}
		return result, found.err
	default:
		result := commandOutput{Job: in.Job, Running: true}
		populateOutput(&result)
		return result, nil
	}
}
