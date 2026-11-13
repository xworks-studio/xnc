// message.go — xnc-uia 管道消息集(agent 侧镜像:src/agent/session/
// cu_windows.go 常量注释,与 shellpipe↔shellhost 的镜像惯例一致)。
//
//	MSG_CU_REQUEST  0x0132 agent→uia payload = proto.CuFrame JSON(utf8)
//	MSG_CU_RESPONSE 0x0133 uia→agent payload = proto.CuFrame JSON,同
//	                      requestId;引擎级错误也走本帧(CU_ERROR 信封)
//	MSG_CU_CONFIG   0x0134 agent→uia 握手后首帧,载荷 {budget,globalInput}
//	                    (会话 Params 下发;uiahost 全局输入双门禁的
//	                    会话侧一半)
package main

const (
	msgCuRequest  uint16 = 0x0132
	msgCuResponse uint16 = 0x0133
	msgCuConfig   uint16 = 0x0134
)

// cuFrameMaxBytes 单帧 payload 硬上限:超限的 CU_TREE 在 dispatchFrame
// 降级为 CU_BAD_REQUEST(ipc.Frame.Encode 对 >9MiB 是 panic,不能触达)。
// 取 proto.MaxSessionFrameBytes(8MiB)保持链路各跳一致。
const cuFrameMaxBytes = 8 << 20
