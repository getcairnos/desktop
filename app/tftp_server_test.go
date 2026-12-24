package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func buildTestRRQ(filename, mode string, opts ...[2]string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0, byte(tftpOpRRQ)})
	buf.WriteString(filename)
	buf.WriteByte(0)
	buf.WriteString(mode)
	buf.WriteByte(0)
	for _, kv := range opts {
		buf.WriteString(kv[0])
		buf.WriteByte(0)
		buf.WriteString(kv[1])
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func tftpClientDownload(t *testing.T, serverAddr, filename string, blkSize int, withTSize bool) ([]byte, uint16, string) {
	t.Helper()
	srvUDP, err := net.ResolveUDPAddr("udp4", serverAddr)
	if err != nil {
		t.Fatalf("resolve server addr: %v", err)
	}
	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen client udp: %v", err)
	}
	defer cli.Close()

	var opts [][2]string
	if blkSize > 0 {
		opts = append(opts, [2]string{"blksize", strconv.Itoa(blkSize)})
	}
	if withTSize {
		opts = append(opts, [2]string{"tsize", "0"})
	}
	rrq := buildTestRRQ(filename, "octet", opts...)
	if _, err := cli.WriteToUDP(rrq, srvUDP); err != nil {
		t.Fatalf("send RRQ: %v", err)
	}

	effBlkSize := tftpDefaultBlkSize
	if blkSize > 0 {
		effBlkSize = blkSize
	}
	var out bytes.Buffer
	buf := make([]byte, 4+effBlkSize+64)
	var expectedBlock uint16 = 1

	for {
		_ = cli.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, peer, err := cli.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("read from server: %v", err)
		}
		if n < 4 {
			t.Fatalf("short packet len=%d", n)
		}
		op := binary.BigEndian.Uint16(buf[0:2])
		switch op {
		case tftpOpERROR:
			code := binary.BigEndian.Uint16(buf[2:4])
			msg := strings.TrimRight(string(buf[4:n]), "\x00")
			return nil, code, msg
		case tftpOpOACK:
			ack := []byte{0, byte(tftpOpACK), 0, 0}
			if _, err := cli.WriteToUDP(ack, peer); err != nil {
				t.Fatalf("send ACK(0): %v", err)
			}
		case tftpOpDATA:
			block := binary.BigEndian.Uint16(buf[2:4])
			if block != expectedBlock {
				t.Fatalf("unexpected block %d, want %d", block, expectedBlock)
			}
			chunk := buf[4:n]
			out.Write(chunk)
			var ack [4]byte
			binary.BigEndian.PutUint16(ack[0:2], tftpOpACK)
			binary.BigEndian.PutUint16(ack[2:4], block)
			if _, err := cli.WriteToUDP(ack[:], peer); err != nil {
				t.Fatalf("send ACK(%d): %v", block, err)
			}
			expectedBlock++
			if len(chunk) < effBlkSize {
				return out.Bytes(), 0, ""
			}
		default:
			t.Fatalf("unexpected opcode %d", op)
		}
	}
}

func TestTFTPServerBasicAndOptionNegotiation(t *testing.T) {
	// Test exact multiple of blksize (1468 * 3 = 4404) + non-multiple (2500)
	payload := make([]byte, 1468*3)
	_, _ = rand.Read(payload)

	srv := NewTFTPServer("127.0.0.1:0", "recovery.bin", payload)
	if err := srv.Start(); err != nil {
		t.Fatalf("start tftp server: %v", err)
	}
	defer srv.Stop()

	// 1. Standard RFC 1350 (512-byte blocks) with leading dot prefix ".recovery.bin"
	got, errCode, errMsg := tftpClientDownload(t, srv.Addr(), ".recovery.bin", 0, false)
	if errCode != 0 {
		t.Fatalf("unexpected TFTP error %d: %s", errCode, errMsg)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d", len(got), len(payload))
	}

	// 2. RFC 2347/2348 blksize=1468 + tsize with leading slash and uppercase "/RECOVERY.BIN"
	got2, errCode2, errMsg2 := tftpClientDownload(t, srv.Addr(), "/RECOVERY.BIN", 1468, true)
	if errCode2 != 0 {
		t.Fatalf("unexpected TFTP error %d: %s", errCode2, errMsg2)
	}
	if !bytes.Equal(got2, payload) {
		t.Fatalf("OACK payload mismatch: got %d bytes, want %d", len(got2), len(payload))
	}

	// Wait briefly for telemetry update
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		tel := srv.Telemetry()
		if tel.TransfersCompleted >= 2 && tel.Percent == 100 && tel.State == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tel := srv.Telemetry()
	if tel.TransfersCompleted != 2 {
		t.Fatalf("expected 2 completed transfers, got %d", tel.TransfersCompleted)
	}
	if tel.BytesSent != int64(len(payload)) || tel.Percent != 100 {
		t.Fatalf("unexpected telemetry: %+v", tel)
	}
}

func TestTFTPServerRejectsUnknownFileAndWRQ(t *testing.T) {
	srv := NewTFTPServer("127.0.0.1:0", "recovery.bin", []byte("firmware-bytes"))
	if err := srv.Start(); err != nil {
		t.Fatalf("start tftp server: %v", err)
	}
	defer srv.Stop()

	// Unknown file -> ERROR(1)
	_, errCode, _ := tftpClientDownload(t, srv.Addr(), "other.bin", 0, false)
	if errCode != tftpErrFileNotFound {
		t.Fatalf("expected FileNotFound (1), got %d", errCode)
	}

	// WRQ -> ERROR(2) AccessViolation
	srvUDP, _ := net.ResolveUDPAddr("udp4", srv.Addr())
	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	wrq := []byte{0, byte(tftpOpWRQ), 'r', 'e', 'c', 0, 'o', 'c', 't', 'e', 't', 0}
	_, _ = cli.WriteToUDP(wrq, srvUDP)
	_ = cli.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 256)
	n, _, err := cli.ReadFromUDP(buf)
	if err != nil || n < 4 {
		t.Fatalf("expected WRQ error response, err=%v n=%d", err, n)
	}
	if op := binary.BigEndian.Uint16(buf[0:2]); op != tftpOpERROR {
		t.Fatalf("expected ERROR opcode, got %d", op)
	}
	if code := binary.BigEndian.Uint16(buf[2:4]); code != tftpErrAccessViolation {
		t.Fatalf("expected AccessViolation (2), got %d", code)
	}
}

func TestTFTPServerStopUnblocksActiveTransferImmediately(t *testing.T) {
	payload := make([]byte, 8192)
	srv := NewTFTPServer("127.0.0.1:0", "recovery.bin", payload)
	if err := srv.Start(); err != nil {
		t.Fatalf("start tftp server: %v", err)
	}

	srvUDP, _ := net.ResolveUDPAddr("udp4", srv.Addr())
	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	// Negotiate a 60s timeout and intentionally stall without sending ACK(0)
	rrq := buildTestRRQ("recovery.bin", "octet", [2]string{"timeout", "60"}, [2]string{"blksize", "1468"})
	_, _ = cli.WriteToUDP(rrq, srvUDP)

	// Wait until server enters transferring state
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.Telemetry().State == "transferring" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if srv.Telemetry().State != "transferring" {
		t.Fatalf("expected transferring state, got %+v", srv.Telemetry())
	}

	start := time.Now()
	srv.Stop()
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("Stop() took too long (%v) while transfer with timeout=60 was stalled", elapsed)
	}
}
