//go:build windows

// tool.go — START_TOOL/STOP_TOOL(0x0130/0x0131)客户端:computer-use
// 会话经 core spawn 桥拉起 xnc-uia(设计 §6.1)。请求/响应布局镜像
// CREATE_SHELL 子集(见 client.go 常量注释)。
package coreclient

import (
	"encoding/binary"
)

// StartTool 请求核心在指定 WTS 会话以指定令牌语义 spawn xnc-uia.exe
// 并回进程描述符(成功响应 [u32 pid][u16 nameLen][pipeName][32B
// secret],与 CREATE_SHELL ok 同形)。拒绝走 RejectedError(NO_ACTIVE_
// SESSION / SESSION_MISMATCH / BAD_PAYLOAD / SPAWN_FAILED /
// PIPE_TIMEOUT / TOKEN_FAILED / RNG_FAILED)。
func (c *Client) StartTool(wtsSession uint32, tokenKind uint8) (pid uint32, pipeName string, secret []byte, err error) {
	f, err := c.roundTrip(rpcTimeout, MsgStartTool, EncodeStartToolReq(wtsSession, tokenKind))
	if err != nil {
		return 0, "", nil, err
	}
	return decodeShellCreateResp(f.Payload)
}

// StopTool 请求核心终止 xnc-uia(0x0131 [u32 pid];核心按存储 handle
// 限定,幂等;绝不按镜像名)。
func (c *Client) StopTool(pid uint32) error {
	p := make([]byte, 4)
	binary.LittleEndian.PutUint32(p, pid)
	_, err := c.roundTrip(rpcTimeout, MsgStopTool, p)
	return err
}

// EncodeStartToolReq 编码 0x0130 请求载荷 [u32 wts][u8 token_kind]
// (导出供测试与 native 镜像核对)。
func EncodeStartToolReq(wts uint32, tokenKind uint8) []byte {
	p := make([]byte, 5)
	binary.LittleEndian.PutUint32(p, wts)
	p[4] = tokenKind
	return p
}
