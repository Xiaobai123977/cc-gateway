package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"cc-gateway/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func bridge(ctx context.Context, addr string) error {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return err
	}
	address := &url.URL{Scheme: "http", Host: addr, Path: "/mcp"}
	identity := &sdk.Implementation{Name: "cc-gateway", Version: mcp.Version}
	dialer := &net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{DialContext: dialer.DialContext, ResponseHeaderTimeout: 65 * time.Second}
	defer transport.CloseIdleConnections()
	client, err := sdk.NewClient(identity, nil).Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: address.String(), HTTPClient: &http.Client{Transport: transport},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		return fmt.Errorf("connect to daemon: %w", err)
	}
	defer client.Close()
	server := sdk.NewServer(identity, nil)
	for tool, err := range client.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list daemon tools: %w", err)
		}
		server.AddTool(tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return client.CallTool(ctx, &sdk.CallToolParams{Name: req.Params.Name, Arguments: req.Params.Arguments})
		})
	}
	return server.Run(ctx, &sdk.StdioTransport{})
}
