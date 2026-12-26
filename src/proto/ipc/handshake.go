// handshake.go — XNIP 双向认证握手(spec §9.3)。
//
// 密钥为 pipe_secret:xnc-core 在 spawn/授权时生成的一次性短 TTL 随机密钥,
// 分别安全递交给 worker(继承句柄)与 agent(RPC 响应)。握手双方各自用
// HMAC-SHA256 证明持有同一 secret;任一侧失败即断连 + 审计 ipc_auth_failed。
//
// 流程(payload 均为固定二进制布局,小端):
//
//	A → B: HELLO      [pid u32][nonce 16B]
//	B → A: HELLO_PROOF [pid u32][nonce 16B][hmac32 = HMAC(secret, A.nonce)]
//	A → B: PROOF       [hmac32 = HMAC(secret, B.nonce)]
//
// PID/映像路径校验(OpenProcess + 签名)在连接层做(C++ 侧 M1 补全);
// 本包只负责证明计算与 payload 编解码,可跨平台单测。
package ipc

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	NonceSize  = 16
	ProofSize  = sha256.Size
	helloLen   = 4 + NonceSize
	helloPrfLn = 4 + NonceSize + ProofSize
	proofLen   = ProofSize
)

// NewNonce 生成 16 字节随机 nonce。
func NewNonce() []byte { n := make([]byte, NonceSize); rand.Read(n); return n }

// Proof 计算 HMAC-SHA256(secret, nonce)。
func Proof(secret, nonce []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write(nonce)
	return m.Sum(nil)
}

// VerifyProof 常量时间比较 HMAC(secret, nonce) 与 got。
func VerifyProof(secret, nonce, got []byte) bool {
	return hmac.Equal(Proof(secret, nonce), got)
}

// EncodeHello 编码 HELLO payload。
func EncodeHello(pid uint32, nonce []byte) []byte {
	if len(nonce) != NonceSize {
		panic("ipc: nonce size")
	}
	p := make([]byte, helloLen)
	binary.LittleEndian.PutUint32(p, pid)
	copy(p[4:], nonce)
	return p
}

// DecodeHello 解码 HELLO payload。
func DecodeHello(p []byte) (pid uint32, nonce []byte, err error) {
	if len(p) != helloLen {
		return 0, nil, fmt.Errorf("ipc: hello payload %d bytes, want %d", len(p), helloLen)
	}
	return binary.LittleEndian.Uint32(p), p[4:helloLen], nil
}

// EncodeHelloProof 编码 HELLO_PROOF payload(应答方回自己的 pid+nonce,
// 并附上对发起方 nonce 的证明)。
func EncodeHelloProof(pid uint32, nonce, proof []byte) []byte {
	if len(nonce) != NonceSize || len(proof) != ProofSize {
		panic("ipc: hello_proof size")
	}
	p := make([]byte, helloPrfLn)
	binary.LittleEndian.PutUint32(p, pid)
	copy(p[4:], nonce)
	copy(p[4+NonceSize:], proof)
	return p
}

// DecodeHelloProof 解码 HELLO_PROOF payload。
func DecodeHelloProof(p []byte) (pid uint32, nonce, proof []byte, err error) {
	if len(p) != helloPrfLn {
		return 0, nil, nil, fmt.Errorf("ipc: hello_proof payload %d bytes, want %d", len(p), helloPrfLn)
	}
	return binary.LittleEndian.Uint32(p), p[4 : 4+NonceSize], p[4+NonceSize:], nil
}

// EncodeProof / DecodeProof 编解码 PROOF payload。
func EncodeProof(proof []byte) []byte {
	if len(proof) != ProofSize {
		panic("ipc: proof size")
	}
	return append([]byte(nil), proof...)
}

func DecodeProof(p []byte) ([]byte, error) {
	if len(p) != proofLen {
		return nil, errors.New("ipc: proof payload size")
	}
	return p, nil
}

// ClientHandshake 执行 M0 双向 HMAC 发起方握手（A→B HELLO, B→A HELLO_PROOF, A→B PROOF）。
// 超时控制由调用方在 rw 上设置 deadline。
func ClientHandshake(rw io.ReadWriter, secret []byte, myPID uint32) (peerPID uint32, err error) {
	if len(secret) == 0 {
		return 0, errors.New("ipc: empty handshake secret")
	}
	myNonce := NewNonce()
	if err := WriteFrame(rw, &Frame{MessageType: MsgHello, Payload: EncodeHello(myPID, myNonce)}); err != nil {
		return 0, fmt.Errorf("ipc: send hello: %w", err)
	}
	resp, err := ReadFrame(rw)
	if err != nil {
		return 0, fmt.Errorf("ipc: read hello_proof: %w", err)
	}
	if resp.MessageType != MsgHelloProof || resp.Flags&FlagError != 0 {
		return 0, fmt.Errorf("ipc: expected hello_proof, got type=0x%04x flags=0x%02x", resp.MessageType, resp.Flags)
	}
	peerPID, peerNonce, peerProof, err := DecodeHelloProof(resp.Payload)
	if err != nil {
		return 0, err
	}
	if !VerifyProof(secret, myNonce, peerProof) {
		return 0, errors.New("ipc: peer failed handshake proof")
	}
	if err := WriteFrame(rw, &Frame{MessageType: MsgProof, Payload: EncodeProof(Proof(secret, peerNonce))}); err != nil {
		return 0, fmt.Errorf("ipc: send proof: %w", err)
	}
	return peerPID, nil
}

// ServerHandshake 执行 M0 双向 HMAC 应答方握手（A→B HELLO, B→A HELLO_PROOF, A→B PROOF）。
// 超时控制由调用方在 rw 上设置 deadline。
func ServerHandshake(rw io.ReadWriter, secret []byte, myPID uint32) (peerPID uint32, err error) {
	if len(secret) == 0 {
		return 0, errors.New("ipc: empty handshake secret")
	}
	hello, err := ReadFrame(rw)
	if err != nil {
		return 0, fmt.Errorf("ipc: read hello: %w", err)
	}
	if hello.MessageType != MsgHello {
		return 0, fmt.Errorf("ipc: expected hello, got type=0x%04x", hello.MessageType)
	}
	peerPID, peerNonce, err := DecodeHello(hello.Payload)
	if err != nil {
		return 0, err
	}
	myNonce := NewNonce()
	hp := EncodeHelloProof(myPID, myNonce, Proof(secret, peerNonce))
	if err := WriteFrame(rw, &Frame{MessageType: MsgHelloProof, Payload: hp}); err != nil {
		return 0, fmt.Errorf("ipc: send hello_proof: %w", err)
	}
	pf, err := ReadFrame(rw)
	if err != nil {
		return 0, fmt.Errorf("ipc: read proof: %w", err)
	}
	if pf.MessageType != MsgProof {
		return 0, fmt.Errorf("ipc: expected proof, got type=0x%04x", pf.MessageType)
	}
	got, err := DecodeProof(pf.Payload)
	if err != nil {
		return 0, err
	}
	if !VerifyProof(secret, myNonce, got) {
		return 0, errors.New("ipc: client failed handshake proof")
	}
	return peerPID, nil
}
