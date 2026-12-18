// Package agent is the OpenDuty check agent: it dials OUT to core, runs the
// checks it is assigned, and ships results over one stream. It listens on no
// port and holds no database credentials (internal/archtest enforces that it
// cannot even link a database driver).
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/version"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// ProtocolMinor is the protocol revision this build speaks.
const ProtocolMinor = 10

type Agent struct {
	Conn      grpc.ClientConnInterface
	State     *State
	Buffer    *Buffer
	Log       *slog.Logger
	Now       func() time.Time // the agent's wall clock (tests skew it)
	BatchSize int
	Version   string
	// Test hooks: FlushEvery is how often the buffer is flushed (default 1s);
	// IntervalOverride replaces every check interval (and its random offset).
	FlushEvery       time.Duration
	IntervalOverride time.Duration
	// PublicOnly limits every probe to public internet addresses (hosted locations).
	PublicOnly bool

	sched     Scheduler
	connected bool
	mu        sync.Mutex
	revoked   bool
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Agent) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *Agent) isConnected() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.connected }
func (a *Agent) setConnected(v bool) {
	a.mu.Lock()
	a.connected = v
	a.mu.Unlock()
}

// Revoked reports whether the server revoked this agent (it then stops for good).
func (a *Agent) Revoked() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.revoked }

// Enroll trades an enrolment token for an identity and stores it.
func Enroll(ctx context.Context, conn grpc.ClientConnInterface, st *State, token, name, version string) error {
	resp, err := agentpb.NewAgentClient(conn).Enroll(ctx, &agentpb.EnrollRequest{
		EnrolmentToken: token, AgentVersion: version, ProtocolMinor: ProtocolMinor, Name: name})
	if err != nil {
		return err
	}
	return st.Update(func(s *State) { s.AgentID, s.Session = resp.AgentId, resp.SessionToken })
}

// Run blocks until ctx is cancelled or the agent is revoked. Checks keep
// running (from the cached assignment set) and results keep buffering whether
// or not the server is reachable.
func (a *Agent) Run(ctx context.Context) error {
	if a.Version == "" {
		a.Version = version.Version
	}
	a.sched = Scheduler{Emit: a.emit, IntervalOverride: a.IntervalOverride, Now: a.now, PublicOnly: a.PublicOnly}
	_, _, _, cached := a.State.Snapshot()
	if len(cached) > 0 {
		a.sched.Apply(ctx, cached)
	}
	defer a.sched.Stop()

	backoff := time.Second
	for ctx.Err() == nil && !a.Revoked() {
		err := a.session(ctx)
		a.setConnected(false)
		if a.Revoked() {
			return errors.New("agent was revoked by the server")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.log().Warn("disconnected", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
		if err == nil || status.Code(err) != codes.Unavailable {
			// A connection that worked for a while resets the backoff.
		}
	}
	return ctx.Err()
}

// emit buffers one result. Results produced while disconnected are marked so
// the batch can say they are replays (the server decides independently anyway).
func (a *Agent) emit(e Entry) {
	e.Offline = !a.isConnected()
	if err := a.Buffer.Add(e); err != nil {
		a.log().Error("buffer write failed", "err", err)
	}
}

func (a *Agent) session(ctx context.Context) error {
	_, tok, _, _ := a.State.Snapshot()
	if tok == "" {
		return errors.New("not enrolled")
	}
	sctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+tok))
	defer cancel()
	stream, err := agentpb.NewAgentClient(a.Conn).Connect(sctx)
	if err != nil {
		return err
	}
	_, _, _, specs := a.State.Snapshot()
	if err := stream.Send(&agentpb.AgentMessage{Body: &agentpb.AgentMessage_Hello{Hello: &agentpb.Hello{
		AgentVersion: a.Version, ProtocolMinor: ProtocolMinor, ClockUnixMs: a.now().UnixMilli(), AssignmentCount: uint32(len(specs))}}}); err != nil {
		return err
	}
	acks := make(chan uint64, 8)
	recvErr := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			switch b := m.Body.(type) {
			case *agentpb.ServerMessage_Session:
				a.setConnected(true)
				_ = a.State.Update(func(s *State) { s.Session = b.Session.SessionToken })
			case *agentpb.ServerMessage_Assignments:
				var ns []Spec
				for _, c := range b.Assignments.Checks {
					ns = append(ns, Spec{ID: c.Id, Kind: c.Kind, Target: c.Target, IntervalSeconds: c.IntervalSeconds,
						TimeoutSeconds: c.TimeoutSeconds, ConfigJSON: c.ConfigJson, Version: c.Version})
				}
				_ = a.State.Update(func(s *State) { s.Assignments = ns })
				a.sched.Apply(ctx, ns)
			case *agentpb.ServerMessage_Ack:
				select {
				case acks <- b.Ack.BatchSeq:
				default:
				}
			case *agentpb.ServerMessage_Revoked:
				a.mu.Lock()
				a.revoked = true
				a.mu.Unlock()
			case *agentpb.ServerMessage_Notice:
				a.log().Warn("notice from server", "text", b.Notice.Text)
			}
		}
	}()

	fe := a.FlushEvery
	if fe <= 0 {
		fe = time.Second
	}
	tick := time.NewTicker(fe)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-recvErr:
			return err
		case <-tick.C:
			if a.Revoked() {
				return nil
			}
			if err := a.flush(stream, acks, recvErr); err != nil {
				return err
			}
		}
	}
}

// flush sends one batch (if any) and waits for its ack. Entries stay in the
// buffer until acked, so a dropped connection loses nothing.
func (a *Agent) flush(stream grpc.BidiStreamingClient[agentpb.AgentMessage, agentpb.ServerMessage], acks <-chan uint64, recvErr <-chan error) error {
	size := a.BatchSize
	if size <= 0 {
		size = 200
	}
	entries, gap := a.Buffer.Peek(size)
	if len(entries) == 0 && gap == nil {
		return nil
	}
	// A batch is either entirely results produced while disconnected (replayed)
	// or entirely live ones, so the batch-level flag is accurate.
	entries = uniformPrefix(entries)
	var seq uint64
	_ = a.State.Update(func(s *State) { s.BatchSeq++; seq = s.BatchSeq })
	b := &agentpb.ResultBatch{BatchSeq: seq}
	replay := len(entries) > 0
	for _, e := range entries {
		b.Results = append(b.Results, &agentpb.CheckResult{CheckId: e.CheckID, TsUnixMs: e.TSMillis, Ok: e.OK,
			LatencyMs: uint32(e.LatencyMS), Error: e.Error, DetailJson: e.Detail})
		if !e.Offline {
			replay = false
		}
	}
	b.Replayed = replay
	if gap != nil {
		b.Gaps = append(b.Gaps, &agentpb.Gap{FromUnixMs: gap.FromMillis, ToUnixMs: gap.ToMillis, Dropped: uint32(gap.Dropped)})
	}
	if err := stream.Send(&agentpb.AgentMessage{Body: &agentpb.AgentMessage_Batch{Batch: b}}); err != nil {
		return err
	}
	select {
	case got := <-acks:
		if got == seq {
			return a.Buffer.Ack(len(entries), gap != nil)
		}
		return fmt.Errorf("unexpected ack %d (sent %d)", got, seq)
	case err := <-recvErr:
		return err
	case <-time.After(15 * time.Second):
		return errors.New("ack timeout")
	}
}

// uniformPrefix returns the longest leading run of entries that share the same
// Offline value.
func uniformPrefix(es []Entry) []Entry {
	for i := 1; i < len(es); i++ {
		if es[i].Offline != es[0].Offline {
			return es[:i]
		}
	}
	return es
}
