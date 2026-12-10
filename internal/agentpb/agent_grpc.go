// Hand-maintained gRPC bindings for agent.proto (the plugin that normally
// generates this file is not part of the toolchain). Keep in step with the
// proto; the wire format is defined by the proto, not by this file.

package agentpb

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	Agent_Enroll_FullMethodName  = "/openduty.agent.v1.Agent/Enroll"
	Agent_Connect_FullMethodName = "/openduty.agent.v1.Agent/Connect"
)

// AgentClient is the client API for the Agent service.
type AgentClient interface {
	Enroll(ctx context.Context, in *EnrollRequest, opts ...grpc.CallOption) (*EnrollResponse, error)
	Connect(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[AgentMessage, ServerMessage], error)
}

type agentClient struct{ cc grpc.ClientConnInterface }

func NewAgentClient(cc grpc.ClientConnInterface) AgentClient { return &agentClient{cc} }

func (c *agentClient) Enroll(ctx context.Context, in *EnrollRequest, opts ...grpc.CallOption) (*EnrollResponse, error) {
	out := new(EnrollResponse)
	if err := c.cc.Invoke(ctx, Agent_Enroll_FullMethodName, in, out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *agentClient) Connect(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[AgentMessage, ServerMessage], error) {
	s, err := c.cc.NewStream(ctx, &Agent_ServiceDesc.Streams[0], Agent_Connect_FullMethodName, opts...)
	if err != nil {
		return nil, err
	}
	return &grpc.GenericClientStream[AgentMessage, ServerMessage]{ClientStream: s}, nil
}

// AgentServer is the server API for the Agent service.
type AgentServer interface {
	Enroll(context.Context, *EnrollRequest) (*EnrollResponse, error)
	Connect(grpc.BidiStreamingServer[AgentMessage, ServerMessage]) error
}

func RegisterAgentServer(s grpc.ServiceRegistrar, srv AgentServer) {
	s.RegisterService(&Agent_ServiceDesc, srv)
}

func _Agent_Enroll_Handler(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(EnrollRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(AgentServer).Enroll(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: Agent_Enroll_FullMethodName}
	handler := func(ctx context.Context, req any) (any, error) {
		return srv.(AgentServer).Enroll(ctx, req.(*EnrollRequest))
	}
	return interceptor(ctx, in, info, handler)
}

func _Agent_Connect_Handler(srv any, stream grpc.ServerStream) error {
	return srv.(AgentServer).Connect(&grpc.GenericServerStream[AgentMessage, ServerMessage]{ServerStream: stream})
}

var Agent_ServiceDesc = grpc.ServiceDesc{
	ServiceName: "openduty.agent.v1.Agent",
	HandlerType: (*AgentServer)(nil),
	Methods:     []grpc.MethodDesc{{MethodName: "Enroll", Handler: _Agent_Enroll_Handler}},
	Streams: []grpc.StreamDesc{{
		StreamName: "Connect", Handler: _Agent_Connect_Handler, ServerStreams: true, ClientStreams: true,
	}},
	Metadata: "agent/v1/agent.proto",
}

// UnimplementedAgentServer can be embedded for forward compatibility.
type UnimplementedAgentServer struct{}

func (UnimplementedAgentServer) Enroll(context.Context, *EnrollRequest) (*EnrollResponse, error) {
	return nil, status.Error(codes.Unimplemented, "method Enroll not implemented")
}
func (UnimplementedAgentServer) Connect(grpc.BidiStreamingServer[AgentMessage, ServerMessage]) error {
	return status.Error(codes.Unimplemented, "method Connect not implemented")
}
