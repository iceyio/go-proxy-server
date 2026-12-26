package admin

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fxamacker/cbor/v2"
)

const (
	wsGUID              = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsOpcodeClose       = 0x08
	wsOpcodePing        = 0x09
	wsOpcodePong        = 0x0A
	wsOpcodeBinary      = 0x02
	maxClientPayloadLen = 64 * 1024
	defaultWSInterval   = 500 * time.Millisecond
	minWSInterval       = 100 * time.Millisecond
	maxWSInterval       = 10 * time.Second
)

func serveMetricsWS(router Snapshotter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isWebSocketUpgrade(r) {
			http.Error(w, "invalid websocket upgrade request", http.StatusBadRequest)
			return
		}
		key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
		if key == "" {
			http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
			return
		}

		interval := parseWSInterval(r.URL.Query().Get("interval"))
		accept := computeWebSocketAccept(key)

		rc := http.NewResponseController(w)
		conn, bufrw, err := rc.Hijack()
		if err != nil {
			http.Error(w, "websocket hijack failed", http.StatusInternalServerError)
			return
		}
		defer conn.Close()

		handshake := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
		if _, err := bufrw.WriteString(handshake); err != nil {
			return
		}
		if err := bufrw.Flush(); err != nil {
			return
		}

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		var writeMu sync.Mutex
		sendFrame := func(opcode byte, payload []byte) error {
			writeMu.Lock()
			defer writeMu.Unlock()
			return writeWSFrame(conn, opcode, payload)
		}

		go readClientFrames(bufrw.Reader, sendFrame, cancel)

		sendSnapshot := func() error {
			data, err := cbor.Marshal(router.Snapshot())
			if err != nil {
				return err
			}
			return sendFrame(wsOpcodeBinary, data)
		}

		if err := sendSnapshot(); err != nil {
			return
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := sendSnapshot(); err != nil {
					return
				}
			}
		}
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for tok := range strings.SplitSeq(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
			return true
		}
	}
	return false
}

func parseWSInterval(raw string) time.Duration {
	if raw == "" {
		return defaultWSInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return defaultWSInterval
	}
	if d < minWSInterval {
		return minWSInterval
	}
	if d > maxWSInterval {
		return maxWSInterval
	}
	return d
}

func computeWebSocketAccept(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func writeWSFrame(w io.Writer, opcode byte, payload []byte) error {
	header := make([]byte, 0, 10)
	header = append(header, 0x80|opcode)
	n := len(payload)
	switch {
	case n < 126:
		header = append(header, byte(n))
	case n <= 65535:
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		header = append(header, 126, ext[0], ext[1])
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, 127)
		header = append(header, ext[:]...)
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	if n > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func readClientFrames(r *bufio.Reader, sendFrame func(opcode byte, payload []byte) error, cancel context.CancelFunc) {
	defer cancel()
	var hdr [2]byte
	var maskKey [4]byte

	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		opcode := hdr[0] & 0x0F
		masked := hdr[1]&0x80 != 0
		payloadLen := uint64(hdr[1] & 0x7F)

		switch payloadLen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(r, ext[:]); err != nil {
				return
			}
			payloadLen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(r, ext[:]); err != nil {
				return
			}
			payloadLen = binary.BigEndian.Uint64(ext[:])
		}

		if payloadLen > maxClientPayloadLen {
			return
		}
		if masked {
			if _, err := io.ReadFull(r, maskKey[:]); err != nil {
				return
			}
		}

		var payload []byte
		if payloadLen > 0 {
			payload = make([]byte, payloadLen)
			if _, err := io.ReadFull(r, payload); err != nil {
				return
			}
			if masked {
				for i := range payload {
					payload[i] ^= maskKey[i%4]
				}
			}
		}

		switch opcode {
		case wsOpcodePing:
			if err := sendFrame(wsOpcodePong, payload); err != nil {
				return
			}
		case wsOpcodeClose:
			_ = sendFrame(wsOpcodeClose, nil)
			return
		}
	}
}
