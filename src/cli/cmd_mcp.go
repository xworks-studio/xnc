// cmd_mcp.go — `xnc mcp` 命令入口（实现拆分在 mcp_server.go / mcp_cupool.go / mcp_tools.go / mcp_schema.go）。
package main

import (
	"errors"
	"os"

	"github.com/spf13/cobra"
)

func newMCPCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run an MCP (Model Context Protocol) JSON-RPC 2.0 server over stdio",
		Long: `Run XNC as a native Model Context Protocol (MCP) server over stdio.

Communicates using newline-delimited JSON-RPC 2.0 on stdin/stdout (all
diagnostics go to stderr). Maintains a stateful Computer-Use session pool so
AI agents can call xnc_cu_snapshot followed by xnc_cu_act with valid refs.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srv := newMCPServer(func() (*Client, error) {
				cl, usage := dial(cmd, true)
				if usage != "" {
					return nil, errors.New(usage)
				}
				return cl, nil
			}, os.Stdin, os.Stdout, os.Stderr)
			defer srv.Close()
			return srv.Serve(cmd.Context())
		},
	}
}
