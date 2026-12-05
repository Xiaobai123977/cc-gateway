package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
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
	var waiting sync.Map
	client, err := sdk.NewClient(identity, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, progress *sdk.ProgressNotificationClientRequest) {
			token, ok := progress.Params.ProgressToken.(string)
			if !ok {
				return
			}
			if forward, ok := waiting.Load(token); ok {
				forward.(func(*sdk.ProgressNotificationParams))(progress.Params)
			}
		},
	}).Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: address.String(), HTTPClient: &http.Client{Transport: transport},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		return fmt.Errorf("connect to daemon: %w", err)
	}
	defer client.Close()
	server := mcp.NewToolServer()
	for tool, err := range client.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list daemon tools: %w", err)
		}
		server.AddTool(tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			params := &sdk.CallToolParams{Name: req.Params.Name, Arguments: req.Params.Arguments}
			original := req.Params.GetProgressToken()
			if original != nil || params.Name == "wait" {
				token := rand.Text()
				params.SetProgressToken(token)
				waiting.Store(token, func(progress *sdk.ProgressNotificationParams) {
					if original == nil {
						ping, cancel := context.WithTimeout(ctx, 3*time.Second)
						defer cancel()
						_ = req.Session.Ping(ping, nil)
						return
					}
					out := *progress
					out.ProgressToken = original
					_ = req.Session.NotifyProgress(ctx, &out)
				})
				defer waiting.Delete(token)
			}
			return client.CallTool(ctx, params)
		})
	}
	return server.Run(ctx, &sdk.StdioTransport{})
}
