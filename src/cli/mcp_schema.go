// mcp_schema.go — MCP 工具目录与 JSON Schema 定义。
package main

func mcpToolExists(name string) bool {
	for _, t := range mcpToolCatalog() {
		if t.Name == name {
			return true
		}
	}
	return false
}

func mcpToolCatalog() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "xnc_list_nodes",
			Description: "List XNC managed nodes (Windows and Linux) with id, name, cluster, status, platform, agent_version, hostname, and os_version.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cluster": map[string]any{"type": "string", "description": "Optional cluster name or UUID to filter nodes."},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_exec",
			Description: "Execute a command or script on an online XNC node. Runs under the console user token by default on Windows (use system=true for owner-only audited SYSTEM token; Linux runs as root).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node":    map[string]any{"type": "string", "description": "Target node name or UUID."},
					"command": map[string]any{"type": "string", "description": "Inline command to run (mutually exclusive with script)."},
					"script":  map[string]any{"type": "string", "description": "Inline multi-line script body up to 256KB (mutually exclusive with command)."},
					"shell":   map[string]any{"type": "string", "enum": []string{"auto", "bash", "sh", "zsh", "pwsh", "powershell", "cmd"}, "description": "Shell interpreter (default: auto; sh/zsh are Linux-only)."},
					"cwd":     map[string]any{"type": "string", "description": "Working directory on the remote node."},
					"timeout": map[string]any{"type": "integer", "minimum": 1, "maximum": execTimeoutMax, "description": "Execution timeout in seconds (1-86400, default 300)."},
					"system":  map[string]any{"type": "boolean", "description": "Run with the Windows SYSTEM token (owner-only, audited; default false)."},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_upload_file",
			Description: "Upload a local file to a remote XNC node with SHA-256 verification (max 256MB).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node":       map[string]any{"type": "string", "description": "Target node name or UUID."},
					"localPath":  map[string]any{"type": "string", "description": "Local source file path."},
					"remotePath": map[string]any{"type": "string", "description": "Absolute destination file path on the remote node."},
				},
				"required":             []string{"node", "localPath", "remotePath"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_download_file",
			Description: "Download a file from a remote XNC node to the local machine with SHA-256 verification.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node":       map[string]any{"type": "string", "description": "Target node name or UUID."},
					"remotePath": map[string]any{"type": "string", "description": "Absolute source file path on the remote node."},
					"localPath":  map[string]any{"type": "string", "description": "Local destination file path."},
				},
				"required":             []string{"node", "remotePath", "localPath"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_apps",
			Description: "List top-level GUI application windows on a Windows node using UI Automation (stateless one-shot).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{"type": "string", "description": "Target Windows node name or UUID."},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_snapshot",
			Description: "Capture a Windows UI Automation element tree snapshot over a stateful pooled session. Returned element refs stay valid for subsequent xnc_cu_act calls on the same node until the next snapshot or xnc_cu_close.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node":        map[string]any{"type": "string", "description": "Target Windows node name or UUID."},
					"scope":       map[string]any{"type": "string", "enum": []string{"all", "apps"}, "description": "Snapshot scope: \"all\" (default) or \"apps\"."},
					"pid":         map[string]any{"type": "integer", "minimum": 0, "description": "Optional process ID to limit snapshot to one application."},
					"budget":      map[string]any{"type": "integer", "minimum": 0, "description": "Optional element count budget (0 = engine default 1200)."},
					"globalInput": map[string]any{"type": "boolean", "description": "Request SendInput session half-gate (also requires node-side XNC_CU_GLOBAL_INPUT=1)."},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_act",
			Description: "Perform a UI Automation action (click, type_text, press_key) on an element ref returned by xnc_cu_snapshot over the node's active pooled CU session.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node":   map[string]any{"type": "string", "description": "Target Windows node name or UUID."},
					"ref":    map[string]any{"type": "string", "description": "Element ref from the latest xnc_cu_snapshot on this node."},
					"action": map[string]any{"type": "string", "enum": []string{"click", "type_text", "press_key"}, "description": "Action to perform."},
					"text":   map[string]any{"type": "string", "description": "Text to type (for action=\"type_text\")."},
					"key":    map[string]any{"type": "string", "description": "Key name or combo such as \"enter\" or \"ctrl+a\" (for action=\"press_key\")."},
					"method": map[string]any{"type": "string", "enum": []string{"auto", "global"}, "description": "Input method: \"auto\" (default) or \"global\" (requires double-gate)."},
					"clicks": map[string]any{"type": "integer", "minimum": 1, "maximum": 3, "description": "Number of clicks for action=\"click\" (1-3, default 1)."},
				},
				"required":             []string{"node", "ref", "action"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_close",
			Description: "Explicitly close and release any pooled Computer-Use session for a node.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{"type": "string", "description": "Target node name or UUID."},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
	}
}
