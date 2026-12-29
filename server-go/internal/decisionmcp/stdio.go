// Package decisionmcp serves Alma's ask_human MCP tool over stdio.
package decisionmcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const progressInterval = 15 * time.Second

type askFunc func(context.Context, json.RawMessage, string) (json.RawMessage, error)

// Run owns one MCP session for the lifetime of the adapter process.
func Run(ctx context.Context) error {
	return serve(ctx, &mcp.StdioTransport{}, Ask, progressInterval)
}

func serve(ctx context.Context, transport mcp.Transport, ask askFunc, interval time.Duration) error {
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	server := mcp.NewServer(&mcp.Implementation{Name: "alma-ask-human", Version: "1.0.0"}, &mcp.ServerOptions{
		// SDK diagnostics may contain client-controlled strings or decoding errors.
		Logger:       slog.New(slog.DiscardHandler),
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	// Use the raw handler so Ask receives the original arguments, including
	// explicit false values and omitted fields, before defaults or validation.
	server.AddTool(&mcp.Tool{
		Name: ToolName, Description: toolDescription,
		InputSchema: inputSchema(), OutputSchema: outputSchema(),
	}, func(request context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// The SDK detaches handlers from the server context. Retain its per-ID
		// cancellation and also stop every wait when this session ends.
		call, stop := context.WithCancel(request)
		defer stop()
		unlink := context.AfterFunc(lifetime, stop)
		defer unlink()
		if lifetime.Err() != nil {
			return nil, lifetime.Err()
		}
		if token := req.Params.GetProgressToken(); token != nil {
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				reportProgress(call, req.Session, token, interval)
			}()
			defer func() {
				stop()
				<-finished
			}()
		}
		threadID, _ := req.Params.Meta["thread_id"].(string)
		answer, err := ask(call, req.Params.Arguments, threadID)
		if call.Err() != nil {
			return nil, call.Err()
		}
		result := new(mcp.CallToolResult)
		if err != nil {
			// Ask supplies a safe, user-facing error. Never include the arguments.
			result.SetError(err)
			return result, nil
		}
		result.StructuredContent = answer
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(answer)}}
		return result, nil
	})
	err := server.Run(lifetime, sessionTransport{transport, cancel})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func reportProgress(ctx context.Context, session *mcp.ServerSession, token any, interval time.Duration) {
	switch token.(type) {
	case string, float64:
	default:
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for count := 1; ; count++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: float64(count), Message: "Waiting for a decision",
			}); err != nil {
				return
			}
		}
	}
}

// SDK shutdown waits for handlers before closing the connection. Detect EOF
// at the read boundary so those handlers can release their HTTP requests.
type sessionTransport struct {
	mcp.Transport
	cancel context.CancelFunc
}

func (t sessionTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sessionConnection{conn, ctx, t.cancel}, nil
}

type sessionConnection struct {
	mcp.Connection
	lifetime context.Context
	cancel   context.CancelFunc
}

func (c sessionConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if err != nil {
		c.cancel()
	}
	return msg, err
}

func (c sessionConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	// A disconnected peer cannot consume a final response.
	if err := c.lifetime.Err(); err != nil {
		return err
	}
	err := c.Connection.Write(ctx, msg)
	if err != nil && ctx.Err() == nil {
		c.cancel()
	}
	return err
}
