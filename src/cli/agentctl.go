// agentctl.go — 本机 agent 控制管道客户端（从 cmd_register.go 拆出，供
// register/deregister/status/upgrade/display/doctor/login 复用）。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"xnc/proto"
)

const (
	agentctlOpRegister   = "register"
	agentctlOpDeregister = "deregister"
	agentctlOpStatus     = "status"
	agentctlOpUpgrade    = "upgrade"

	agentctlStateUnregistered = "unregistered"
	agentctlStateRegistered   = "registered"
	agentctlStateOnline       = "online"
)

type agentctlReq struct {
	Op        string `json:"op"`
	Server    string `json:"server,omitempty"`
	ClusterID string `json:"clusterId,omitempty"`
	JWT       string `json:"jwt,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Action    string `json:"action,omitempty"`
}

type agentctlUpdate struct {
	Phase string `json:"phase"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
}

type agentctlDisplay struct {
	DriverInstalled bool   `json:"driverInstalled"`
	DevicePresent   bool   `json:"devicePresent"`
	VirtualActive   bool   `json:"virtualActive"`
	PhysicalActive  bool   `json:"physicalActive"`
	LidClosed       bool   `json:"lidClosed"`
	LidKnown        bool   `json:"lidKnown"`
	ForceLid        string `json:"forceLid,omitempty"`
	AutoActive      bool   `json:"autoActive"`
	ManualActive    bool   `json:"manualActive"`
	Enabled         bool   `json:"enabled"`
}

type agentctlResp struct {
	OK        bool             `json:"ok"`
	NodeID    string           `json:"nodeId,omitempty"`
	State     string           `json:"state,omitempty"`
	Server    string           `json:"server,omitempty"`
	ClusterID string           `json:"clusterId,omitempty"`
	Channel   string           `json:"channel,omitempty"`
	Version   string           `json:"version,omitempty"`
	Triggered bool             `json:"triggered"`
	Note      string           `json:"note,omitempty"`
	Update    *agentctlUpdate  `json:"update,omitempty"`
	Display   *agentctlDisplay `json:"display,omitempty"`
	Error     string           `json:"error,omitempty"`
}

var agentctlDial = func(ctx context.Context, pipe string) (net.Conn, error) {
	return dialAgentCtlPipe(ctx, pipe)
}

const agentctlMaxLine = 1 << 20

func agentctlRoundTrip(ctx context.Context, req agentctlReq) (agentctlResp, error) {
	conn, err := agentctlDial(ctx, agentctlPipeName())
	if err != nil {
		return agentctlResp{}, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	b, err := json.Marshal(req)
	if err != nil {
		return agentctlResp{}, err
	}
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return agentctlResp{}, fmt.Errorf("write request: %w", err)
	}
	line, err := bufio.NewReader(io.LimitReader(conn, agentctlMaxLine)).ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return agentctlResp{}, fmt.Errorf("read response: %w", err)
	}
	var resp agentctlResp
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err != nil {
		return agentctlResp{}, fmt.Errorf("decode response: %w", err)
	}
	return resp, nil
}

func agentctlCall(req agentctlReq) (agentctlResp, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()
	return agentctlRoundTrip(ctx, req)
}

func pipeAPIError(pipeErr string) *proto.APIError {
	if code, msg, ok := strings.Cut(pipeErr, ": "); ok {
		return proto.Err(0, code, msg)
	}
	return proto.Err(0, proto.CodeInternal, pipeErr)
}

func pipeExitCode(pipeErr string) int {
	code, _, ok := strings.Cut(pipeErr, ": ")
	if !ok {
		return exitInternal
	}
	return ExitCode(proto.Err(0, strings.ToUpper(code), ""))
}

func errPipeUnreachable(err error) *proto.APIError {
	return proto.Err(0, "NETWORK", fmt.Sprintf(
		"agent service not reachable: %v (is XNC installed and the XNCAgent service running?)", err))
}

func failPipeOp(cmd *cobra.Command, resp agentctlResp) error {
	switch strings.ToUpper(pipeAPIError(resp.Error).Code) {
	case proto.CodeForbidden:
		fmt.Fprintln(os.Stderr, "deregister requires an administrator console - re-run from an elevated terminal")
	case proto.CodeMachineIDConflict:
		fmt.Fprintln(os.Stderr, "this machine is registered to another cluster - re-run with --force to rebind it")
	}
	if jsonOut(cmd) {
		PrintJSON(false, nil, pipeAPIError(resp.Error))
	} else {
		fmt.Fprintln(os.Stderr, "xnc: "+resp.Error)
	}
	return &exitError{code: pipeExitCode(resp.Error), msg: resp.Error}
}
