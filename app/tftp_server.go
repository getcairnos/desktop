package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tftpOpRRQ   uint16 = 1
	tftpOpWRQ   uint16 = 2
	tftpOpDATA  uint16 = 3
	tftpOpACK   uint16 = 4
	tftpOpERROR uint16 = 5
	tftpOpOACK  uint16 = 6

	tftpErrFileNotFound    uint16 = 1
	tftpErrAccessViolation uint16 = 2
	tftpErrIllegalOp       uint16 = 4

	tftpDefaultBlkSize = 512
	tftpMinBlkSize     = 8
	tftpMaxBlkSize     = 65464
	tftpDefaultTimeout = 2 * time.Second
	tftpMaxRetries     = 6
	tftpMaxConcurrent  = 4
)

// TFTPTelemetry exposes thread-safe progress and state for the built-in TFTP recovery server.
type TFTPTelemetry struct {
	State              string `json:"state"` // "stopped" | "listening" | "transferring" | "completed" | "error"
	ListenAddr         string `json:"listen_addr,omitempty"`
	ExpectedFile       string `json:"expected_file,omitempty"`
	PeerIP             string `json:"peer_ip,omitempty"`
	RequestedFile      string `json:"requested_file,omitempty"`
	BytesSent          int64  `json:"bytes_sent"`
	TotalBytes         int64  `json:"total_bytes"`
	Percent            int    `json:"percent"`
	TransfersCompleted int    `json:"transfers_completed"`
	LastError          string `json:"last_error,omitempty"`
	StartedAt          string `json:"started_at,omitempty"`
	CompletedAt        string `json:"completed_at,omitempty"`
}

// TFTPServer is a pure-Go, read-only TFTP server (RFC 1350 + RFC 2347/2348/2349)
// designed for resilient U-Boot router firmware recovery over UDP :69.
type TFTPServer struct {
	mu                 sync.Mutex
	conn               *net.UDPConn
	listenAddr         string
	expectedFile       string
	payload            []byte
	stopped            bool
	stopCh             chan struct{}
	wg                 sync.WaitGroup
	telemetry          TFTPTelemetry
	retryTimeout       time.Duration
	onTransferComplete func(TFTPTelemetry)
	activeTransfers    int
	nextTransferID     uint64
	activeTransferID   uint64
}

// NewTFTPServer creates a new read-only TFTP server serving payload under expectedFile.
func NewTFTPServer(listenAddr, expectedFile string, payload []byte) *TFTPServer {
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = "0.0.0.0:69"
	}
	ef := normalizeTFTPFilename(expectedFile)
	if ef == "" {
		ef = "recovery.bin"
	}
	return &TFTPServer{
		listenAddr:   addr,
		expectedFile: ef,
		payload:      payload,
		retryTimeout: tftpDefaultTimeout,
		telemetry: TFTPTelemetry{
			State:        "stopped",
			ListenAddr:   addr,
			ExpectedFile: ef,
			TotalBytes:   int64(len(payload)),
		},
	}
}

func normalizeTFTPFilename(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, `/\.`)
	return s
}

// SetOnTransferComplete registers an optional callback invoked when a firmware transfer completes.
func (s *TFTPServer) SetOnTransferComplete(fn func(TFTPTelemetry)) {
	s.mu.Lock()
	s.onTransferComplete = fn
	s.mu.Unlock()
}

// Start binds the UDP socket on 0.0.0.0:69 (or configured listenAddr) and begins serving RRQs.
func (s *TFTPServer) Start() error {
	s.mu.Lock()
	if s.conn != nil && !s.stopped {
		s.mu.Unlock()
		return nil
	}
	if len(s.payload) == 0 {
		s.mu.Unlock()
		return errors.New("固件内容为空，无法启动 TFTP 服务")
	}
	udpAddr, err := net.ResolveUDPAddr("udp4", s.listenAddr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("解析 TFTP 监听地址失败: %w", err)
	}
	conn, err := net.ListenUDP("udp4", udpAddr)
	if err != nil {
		s.telemetry.State = "error"
		s.telemetry.LastError = fmt.Sprintf("监听 %s 失败（可能被其他程序占用或权限不足）: %v", s.listenAddr, err)
		s.mu.Unlock()
		return fmt.Errorf("监听 UDP %s 失败: %w", s.listenAddr, err)
	}
	s.conn = conn
	s.stopped = false
	s.stopCh = make(chan struct{})
	actualAddr := conn.LocalAddr().String()
	s.telemetry = TFTPTelemetry{
		State:        "listening",
		ListenAddr:   actualAddr,
		ExpectedFile: s.expectedFile,
		TotalBytes:   int64(len(s.payload)),
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	s.wg.Add(1)
	s.mu.Unlock()

	go s.serveLoop(conn, s.stopCh)
	return nil
}

// Stop gracefully closes the UDP listener and waits for active loops to exit.
func (s *TFTPServer) Stop() {
	s.mu.Lock()
	if s.stopped && s.conn == nil {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	if s.stopCh != nil {
		select {
		case <-s.stopCh:
		default:
			close(s.stopCh)
		}
	}
	conn := s.conn
	s.conn = nil
	if s.telemetry.State == "listening" || s.telemetry.State == "transferring" {
		s.telemetry.State = "stopped"
	}
	s.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
	s.wg.Wait()
}

// Addr returns the bound UDP address string (useful when listening on port 0 in tests).
func (s *TFTPServer) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		return s.conn.LocalAddr().String()
	}
	return s.telemetry.ListenAddr
}

// Telemetry returns a snapshot of the server's current state and transfer progress.
func (s *TFTPServer) Telemetry() TFTPTelemetry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.telemetry
}

func (s *TFTPServer) serveLoop(conn *net.UDPConn, stopCh <-chan struct{}) {
	defer s.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, peer, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-stopCh:
				return
			default:
			}
			// Resilient against transient Windows NIC link flaps on 0.0.0.0:69
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if n < 2 || peer == nil {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		op := binary.BigEndian.Uint16(pkt[0:2])
		switch op {
		case tftpOpRRQ:
			s.mu.Lock()
			if s.activeTransfers >= tftpMaxConcurrent {
				s.mu.Unlock()
				continue
			}
			s.activeTransfers++
			s.mu.Unlock()
			s.wg.Add(1)
			go func(p []byte, clientAddr *net.UDPAddr) {
				defer func() {
					s.mu.Lock()
					if s.activeTransfers > 0 {
						s.activeTransfers--
					}
					s.mu.Unlock()
					s.wg.Done()
				}()
				s.handleRRQ(p, clientAddr, stopCh)
			}(pkt, peer)
		case tftpOpWRQ:
			_ = sendTFTPError(conn, peer, tftpErrAccessViolation, "read-only recovery server")
		default:
			_ = sendTFTPError(conn, peer, tftpErrIllegalOp, "unsupported opcode")
		}
	}
}

func parseTFTPRRQ(pkt []byte) (filename, mode string, opts map[string]string, err error) {
	if len(pkt) < 4 {
		return "", "", nil, errors.New("short RRQ packet")
	}
	parts := bytes.Split(pkt[2:], []byte{0})
	if len(parts) < 2 {
		return "", "", nil, errors.New("malformed RRQ packet")
	}
	filename = string(parts[0])
	mode = strings.ToLower(string(parts[1]))
	if filename == "" || mode == "" {
		return "", "", nil, errors.New("empty filename or mode in RRQ")
	}
	opts = make(map[string]string)
	for i := 2; i+1 < len(parts); i += 2 {
		k := strings.ToLower(strings.TrimSpace(string(parts[i])))
		v := strings.TrimSpace(string(parts[i+1]))
		if k != "" {
			opts[k] = v
		}
	}
	return filename, mode, opts, nil
}

func sendTFTPError(conn *net.UDPConn, peer *net.UDPAddr, code uint16, msg string) error {
	pkt := make([]byte, 4+len(msg)+1)
	binary.BigEndian.PutUint16(pkt[0:2], tftpOpERROR)
	binary.BigEndian.PutUint16(pkt[2:4], code)
	copy(pkt[4:], msg)
	pkt[len(pkt)-1] = 0
	_, err := conn.WriteToUDP(pkt, peer)
	return err
}

func buildTFTPOACK(negotiated [][2]string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0, byte(tftpOpOACK)})
	for _, kv := range negotiated {
		buf.WriteString(kv[0])
		buf.WriteByte(0)
		buf.WriteString(kv[1])
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func (s *TFTPServer) handleRRQ(pkt []byte, peer *net.UDPAddr, stopCh <-chan struct{}) {
	rawFile, _, opts, err := parseTFTPRRQ(pkt)
	if err != nil {
		return
	}

	// Open an ephemeral TID UDP socket bound to 0.0.0.0:0 per RFC 1350.
	tidConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer tidConn.Close()

	// Ensure Stop() immediately unblocks any pending ReadFromUDP on tidConn (even if client negotiated timeout=255).
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stopCh:
			_ = tidConn.Close()
		case <-done:
		}
	}()

	normReq := normalizeTFTPFilename(rawFile)
	s.mu.Lock()
	expected := s.expectedFile
	payload := s.payload
	baseTimeout := s.retryTimeout
	s.mu.Unlock()

	if !strings.EqualFold(normReq, expected) {
		_ = sendTFTPError(tidConn, peer, tftpErrFileNotFound, "file not found")
		return
	}

	blkSize := tftpDefaultBlkSize
	timeout := baseTimeout
	if timeout <= 0 {
		timeout = tftpDefaultTimeout
	}

	var negotiated [][2]string
	if v, ok := opts["blksize"]; ok {
		if n, perr := strconv.Atoi(v); perr == nil && n >= tftpMinBlkSize && n <= tftpMaxBlkSize {
			blkSize = n
			negotiated = append(negotiated, [2]string{"blksize", strconv.Itoa(blkSize)})
		}
	}
	if _, ok := opts["tsize"]; ok {
		negotiated = append(negotiated, [2]string{"tsize", strconv.Itoa(len(payload))})
	}
	if v, ok := opts["timeout"]; ok {
		if sec, perr := strconv.Atoi(v); perr == nil && sec >= 1 && sec <= 255 {
			timeout = time.Duration(sec) * time.Second
			negotiated = append(negotiated, [2]string{"timeout", strconv.Itoa(sec)})
		}
	}

	peerIP := ""
	if peer.IP != nil {
		peerIP = peer.IP.String()
	}

	s.mu.Lock()
	s.nextTransferID++
	myID := s.nextTransferID
	s.activeTransferID = myID
	s.telemetry.State = "transferring"
	s.telemetry.PeerIP = peerIP
	s.telemetry.RequestedFile = rawFile
	s.telemetry.BytesSent = 0
	s.telemetry.TotalBytes = int64(len(payload))
	s.telemetry.Percent = 0
	s.telemetry.LastError = ""
	s.mu.Unlock()

	ackBuf := make([]byte, 512)

	// RFC 2347 OACK handshake if client negotiated options
	if len(negotiated) > 0 {
		oackPkt := buildTFTPOACK(negotiated)
		if !s.sendAndWaitACK(tidConn, peer, oackPkt, 0, timeout, ackBuf, stopCh) {
			s.markTransferError(myID, "等待客户端 OACK 确认超时")
			return
		}
	}

	totalLen := len(payload)
	offset := 0
	var blockNum uint16 = 1
	dataBuf := make([]byte, 4+blkSize)

	for {
		select {
		case <-stopCh:
			return
		default:
		}

		end := offset + blkSize
		if end > totalLen {
			end = totalLen
		}
		chunk := payload[offset:end]
		binary.BigEndian.PutUint16(dataBuf[0:2], tftpOpDATA)
		binary.BigEndian.PutUint16(dataBuf[2:4], blockNum)
		copy(dataBuf[4:], chunk)
		pktToSend := dataBuf[:4+len(chunk)]

		if !s.sendAndWaitACK(tidConn, peer, pktToSend, blockNum, timeout, ackBuf, stopCh) {
			s.markTransferError(myID, fmt.Sprintf("传输块 #%d 超时（已发送 %d/%d 字节）", blockNum, offset, totalLen))
			return
		}

		offset = end
		pct := 100
		if totalLen > 0 {
			pct = int(int64(offset) * 100 / int64(totalLen))
			if pct > 100 {
				pct = 100
			}
		}
		s.mu.Lock()
		if s.activeTransferID == myID {
			s.telemetry.BytesSent = int64(offset)
			s.telemetry.Percent = pct
		}
		s.mu.Unlock()

		// Final packet per RFC 1350: len(chunk) < blkSize (including 0-byte terminator when totalLen % blkSize == 0)
		if len(chunk) < blkSize {
			break
		}
		blockNum++ // Natural uint16 wraparound (65535 -> 0 -> 1) supports > 32 MiB files at 512-byte blocks
	}

	var cb func(TFTPTelemetry)
	var snap TFTPTelemetry
	s.mu.Lock()
	s.telemetry.State = "completed"
	s.telemetry.BytesSent = int64(totalLen)
	s.telemetry.Percent = 100
	s.telemetry.TransfersCompleted++
	s.telemetry.CompletedAt = time.Now().UTC().Format(time.RFC3339)
	s.telemetry.LastError = ""
	snap = s.telemetry
	cb = s.onTransferComplete
	s.mu.Unlock()

	if cb != nil {
		go cb(snap)
	}
}

func (s *TFTPServer) sendAndWaitACK(conn *net.UDPConn, peer *net.UDPAddr, pkt []byte, expectedBlock uint16, timeout time.Duration, ackBuf []byte, stopCh <-chan struct{}) bool {
	for attempt := 0; attempt < tftpMaxRetries; attempt++ {
		select {
		case <-stopCh:
			return false
		default:
		}
		if _, err := conn.WriteToUDP(pkt, peer); err != nil {
			return false
		}
		deadline := time.Now().Add(timeout)
		for {
			select {
			case <-stopCh:
				return false
			default:
			}
			_ = conn.SetReadDeadline(deadline)
			n, from, err := conn.ReadFromUDP(ackBuf)
			if err != nil {
				break // retry send
			}
			if from == nil || !from.IP.Equal(peer.IP) || from.Port != peer.Port {
				continue
			}
			if n < 4 {
				continue
			}
			op := binary.BigEndian.Uint16(ackBuf[0:2])
			if op == tftpOpERROR {
				return false
			}
			if op == tftpOpACK {
				gotBlock := binary.BigEndian.Uint16(ackBuf[2:4])
				if gotBlock == expectedBlock {
					return true
				}
			}
		}
	}
	return false
}

func (s *TFTPServer) markTransferError(transferID uint64, msg string) {
	s.mu.Lock()
	if !s.stopped && s.activeTransferID == transferID && s.telemetry.State == "transferring" {
		s.telemetry.State = "listening"
		s.telemetry.LastError = msg
	}
	s.mu.Unlock()
}
