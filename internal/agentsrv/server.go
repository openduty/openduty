// Package agentsrv is core's end of the agent protocol. Agents dial in; core
// never dials out. The org and agent identity come from the session token
// (resolved server-side), never from message content.
package agentsrv

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/tenancy"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Protocol versions. Core accepts agents up to two minors behind.
const (
	CurrentMinor = 11
	MaxLag       = 2
)

type Server struct {
	agentpb.UnimplementedAgentServer
	BatchSlots chan struct{} // nil means unlimited
	Store      *tenancy.Store
	Raiser     core.Raiser
	// Secrets decrypts check credentials for the agents that run those checks. Nil: none are sent.
	Secrets *checks.Box
	Log     *slog.Logger
	// PollEvery is how often an open stream re-checks assignments and revocation.
	PollEvery time.Duration
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func hash(tok string) []byte { h := sha256.Sum256([]byte(tok)); return h[:] }

func newToken(prefix string) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// HashEnrolmentToken is exported for the admin API that mints enrolments.
func HashEnrolmentToken(tok string) []byte { return hash(tok) }

// NewEnrolmentToken returns a fresh enrolment token (shown once).
func NewEnrolmentToken() string { return newToken("odenr_") }

func (s *Server) Enroll(ctx context.Context, req *agentpb.EnrollRequest) (*agentpb.EnrollResponse, error) {
	if !strings.HasPrefix(req.EnrolmentToken, "odenr_") {
		return nil, status.Error(codes.Unauthenticated, "invalid enrolment token")
	}
	sess := newToken("odses_")
	id, org, err := s.Store.AgentEnrol(ctx, hash(req.EnrolmentToken), req.Name, hash(sess), trim(req.AgentVersion, 40), int(req.ProtocolMinor))
	if errors.Is(err, tenancy.ErrBadEnrolment) {
		return nil, status.Error(codes.Unauthenticated, "invalid enrolment token")
	}
	if err != nil {
		s.log().Error("enrol", "err", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// A new agent must receive the checks its labels select straight away.
	if err := s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error { return checks.Reconcile(ctx, tx) }); err != nil {
		s.log().Error("reconcile after enrol", "err", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// req.Labels are deliberately ignored: labels come from the enrolment, so an
	// agent cannot opt itself into checks it was not meant to run.
	return &agentpb.EnrollResponse{AgentId: id, SessionToken: sess}, nil
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func bearer(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("authorization"); len(v) > 0 {
		return strings.TrimPrefix(v[0], "Bearer ")
	}
	return ""
}

// Connect serves one agent stream.
func (s *Server) Connect(stream grpc.BidiStreamingServer[agentpb.AgentMessage, agentpb.ServerMessage]) error {
	ctx := stream.Context()
	tok := bearer(ctx)
	agentID, orgID, ok, err := s.Store.AgentResolve(ctx, hash(tok))
	if err != nil {
		return status.Error(codes.Internal, "internal error")
	}
	if !ok {
		return status.Error(codes.Unauthenticated, "unknown or revoked session")
	}

	// Rotate: the agent gets a new token on every connection; the old one is
	// valid for two more minutes in case this message is lost.
	next := newToken("odses_")
	if err := s.Store.AgentRotate(ctx, agentID, hash(next)); err != nil {
		return status.Error(codes.Internal, "internal error")
	}
	if err := stream.Send(&agentpb.ServerMessage{Body: &agentpb.ServerMessage_Session{Session: &agentpb.SessionUpdate{
		SessionToken: next, ServerUnixMs: time.Now().UnixMilli()}}}); err != nil {
		return err
	}

	info := checks.AgentInfo{ID: agentID}
	inbox := make(chan *agentpb.AgentMessage)
	recvErr := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			select {
			case inbox <- m:
			case <-ctx.Done():
				return
			}
		}
	}()

	poll := s.PollEvery
	if poll <= 0 {
		poll = 5 * time.Second
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	sentVersion := ""
	pushAssignments := func() error {
		var specs []checks.Spec
		var ver string
		if err := s.Store.InTenant(ctx, orgID, "", func(tx tenancy.TenantTx) (e error) {
			specs, ver, e = checks.AssignmentsForBox(ctx, tx, agentID, s.Secrets)
			return
		}); err != nil {
			return err
		}
		if ver == sentVersion {
			return nil
		}
		sentVersion = ver
		out := &agentpb.Assignments{}
		for _, c := range specs {
			out.Checks = append(out.Checks, &agentpb.CheckSpec{Id: c.ID, Kind: c.Kind, Target: c.Target,
				IntervalSeconds: uint32(c.IntervalSeconds), TimeoutSeconds: uint32(c.TimeoutSeconds), ConfigJson: c.ConfigJSON, Version: uint64(c.Version)})
		}
		return stream.Send(&agentpb.ServerMessage{Body: &agentpb.ServerMessage_Assignments{Assignments: out}})
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-recvErr:
			if errors.Is(err, io.EOF) || status.Code(err) == codes.Canceled {
				return nil
			}
			return err
		case <-tick.C:
			if active, err := s.Store.AgentActive(ctx, agentID); err == nil && !active {
				_ = stream.Send(&agentpb.ServerMessage{Body: &agentpb.ServerMessage_Revoked{Revoked: &agentpb.Revoked{Reason: "agent revoked"}}})
				return status.Error(codes.PermissionDenied, "agent revoked")
			}
			if err := pushAssignments(); err != nil {
				return status.Error(codes.Internal, "internal error")
			}
		case m := <-inbox:
			switch b := m.Body.(type) {
			case *agentpb.AgentMessage_Hello:
				h := b.Hello
				info.SkewMS = time.Now().UnixMilli() - h.ClockUnixMs
				_ = s.Store.AgentTouch(ctx, agentID, trim(h.AgentVersion, 40), int(h.ProtocolMinor), info.SkewMS)
				if lag := CurrentMinor - int(h.ProtocolMinor); lag >= MaxLag {
					_ = stream.Send(&agentpb.ServerMessage{Body: &agentpb.ServerMessage_Notice{Notice: &agentpb.Notice{
						Text: "this agent speaks an old protocol and will stop being accepted; please upgrade"}}})
				}
				if int(h.ProtocolMinor) < CurrentMinor-MaxLag {
					return status.Error(codes.FailedPrecondition, "agent protocol is too old; upgrade the agent")
				}
				// An upgraded agent may now be eligible for checks of kinds it could not
				// run before, so recompute assignments before sending them.
				decls, refused := parseDeclarations(h.Kinds)
				if refused != "" {
					_ = stream.Send(&agentpb.ServerMessage{Body: &agentpb.ServerMessage_Notice{Notice: &agentpb.Notice{Text: refused}}})
				}
				if err := s.Store.InTenant(ctx, orgID, "", func(tx tenancy.TenantTx) error {
					if err := checks.StoreDeclarations(ctx, tx, agentID, decls); err != nil {
						return err
					}
					return checks.Reconcile(ctx, tx)
				}); err != nil {
					s.log().Error("reconcile on hello", "agent", agentID, "err", err)
					return status.Error(codes.Internal, "internal error")
				}
				if err := pushAssignments(); err != nil {
					return status.Error(codes.Internal, "internal error")
				}
			case *agentpb.AgentMessage_Ping:
				_ = s.Store.AgentTouch(ctx, agentID, "", 0, info.SkewMS)
			case *agentpb.AgentMessage_Batch:
				if s.BatchSlots != nil {
					select {
					case s.BatchSlots <- struct{}{}:
					default:
						return status.Error(codes.ResourceExhausted, "result capacity busy, reconnect to replay")
					}
				}
				err := s.handleBatch(ctx, stream, orgID, info, b.Batch)
				if s.BatchSlots != nil {
					<-s.BatchSlots
				}
				if err != nil {
					s.log().Error("batch", "agent", agentID, "err", err)
					return status.Error(codes.Internal, "internal error")
				}
			}
		}
	}
}

func (s *Server) handleBatch(ctx context.Context, stream grpc.BidiStreamingServer[agentpb.AgentMessage, agentpb.ServerMessage], orgID string, info checks.AgentInfo, pb *agentpb.ResultBatch) error {
	b := checks.Batch{Seq: int64(pb.BatchSeq), Replayed: pb.Replayed}
	for _, r := range pb.Results {
		b.Results = append(b.Results, checks.Result{CheckID: r.CheckId, TS: time.UnixMilli(r.TsUnixMs), OK: r.Ok,
			LatencyMS: int(r.LatencyMs), Error: r.Error, DetailJSON: r.DetailJson})
	}
	for _, g := range pb.Gaps {
		b.Gaps = append(b.Gaps, checks.Gap{From: time.UnixMilli(g.FromUnixMs), To: time.UnixMilli(g.ToUnixMs), Dropped: int(g.Dropped)})
	}
	if len(b.Results) > 5000 {
		return errors.New("batch too large")
	}
	err := s.Store.InTenant(ctx, orgID, "", func(tx tenancy.TenantTx) error {
		st, err := checks.IngestBatch(ctx, tx, info, b)
		if err != nil {
			return err
		}
		for _, id := range st.Evaluate {
			if _, err := checks.Evaluate(ctx, tx, s.Raiser, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return stream.Send(&agentpb.ServerMessage{Body: &agentpb.ServerMessage_Ack{Ack: &agentpb.BatchAck{BatchSeq: pb.BatchSeq}}})
}

// parseDeclarations validates the kinds an agent declared in Hello. A bad declaration is dropped and named in a
// notice back to the agent; the rest still count, so one typo does not take a custom agent's other kinds away.
func parseDeclarations(in []*agentpb.KindDeclaration) (ok []checks.Declaration, refused string) {
	var msgs []string
	seen := map[string]bool{}
	for i, k := range in {
		if i >= 10 {
			msgs = append(msgs, "at most 10 kinds per agent; the rest were ignored")
			break
		}
		d, err := checks.ParseDeclaration(k.Name, k.Title, k.TargetLabel, k.TargetPlaceholder, k.ConfigSchemaJson, k.Secrets)
		switch {
		case err != nil:
			msgs = append(msgs, fmt.Sprintf("kind %q refused: %v", trim(k.Name, 40), err))
		case seen[d.Name]:
			msgs = append(msgs, fmt.Sprintf("kind %q declared twice; the first was kept", d.Name))
		default:
			seen[d.Name] = true
			ok = append(ok, d)
		}
	}
	return ok, trim(strings.Join(msgs, "; "), 500)
}
