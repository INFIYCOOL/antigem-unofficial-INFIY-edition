package devicelink

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"io"

	"github.com/google/uuid"
)

// DL02 local v1. One ordered request at a time. No method accepts a
// path, URI, arbitrary method name, agent credential or network target.
const (
	ipcVersion           = 1
	lifecycle            = 1
	provider             = 2
	enrollmentCapability = 3
	serviceCapability    = 4
	headerSize           = 83
	chunkLimit           = 32 << 10
)
const (
	snapshot byte = iota + 1
	enableLink
	disableLink
	promoteLink
	stopLink
	foregroundLink
	backgroundLink
)

const (
	registerProvider byte = iota + 1
	beginStream
	streamChunk
	finishStream
	cancelStream
)

const (
	ok byte = iota
	incompatible
	wrongOwner
	stale
	unsupported
	invalid
	bindFailed
	denied
)

type ipcSession struct {
	runtime    *Runtime
	pipe       io.ReadWriter
	borrowed   *session
	loan       *desktopLoan
	key        [32]byte
	header     [headerSize]byte
	background bool
	available  bool
	stream     hash.Hash
	pairing    *enrollment
	proposal   *proposal
}

func tag(key []byte, direction byte, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte{direction})
	mac.Write(binary.BigEndian.AppendUint32(nil, uint32(len(body))))
	mac.Write(body)
	return mac.Sum(nil)
}

func (r *Runtime) serveIPC() {
	defer r.cancel()
	s := ipcSession{runtime: r, pipe: r.owner}
	defer s.withdraw()
	s.serve(uuid.MustParse(r.Status().Generation))
}

func (s *ipcSession) serve(generation uuid.UUID) {
	r := s.runtime
	defer clear(s.key[:])
	// Secret and expected session binding arrive only on the inherited pipe.
	h := s.header[:]
	h[0], h[1] = ipcVersion, lifecycle
	profile := uuid.MustParse(r.opts.Profile)
	copy(h[11:27], generation[:])
	copy(h[67:], profile[:])
	if s.borrowed == nil {
		if _, err := io.ReadFull(s.pipe, s.key[:]); err != nil {
			return
		}
	}
	if _, err := io.ReadFull(s.pipe, h[27:67]); err != nil || binary.BigEndian.Uint64(h[59:67]) == 0 {
		return
	}
	if !s.event(ok, nil) {
		return
	}
	var length [4]byte
	buf := make([]byte, headerSize+chunkLimit+sha256.Size)
	defer clear(buf)
	for id := uint64(1); id != 0; id++ {
		if _, err := io.ReadFull(s.pipe, length[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(length[:])
		if n < headerSize || n > headerSize+chunkLimit {
			return
		}
		if _, err := io.ReadFull(s.pipe, buf[:n+sha256.Size]); err != nil {
			return
		}
		body := buf[:n]
		if !hmac.Equal(tag(s.key[:], 0, body), buf[n:n+sha256.Size]) || r.ctx.Err() != nil {
			return
		}
		h[1], h[2] = body[1], body[2]
		binary.BigEndian.PutUint64(h[3:], id)
		switch {
		case body[0] != ipcVersion:
			s.event(incompatible, nil)
			return
		case !bytes.Equal(body[27:59], h[27:59]) || !bytes.Equal(body[67:headerSize], h[67:]):
			s.event(wrongOwner, nil)
			return
		case !bytes.Equal(body[3:27], h[3:27]) || !bytes.Equal(body[59:67], h[59:67]):
			s.event(stale, nil)
			return
		}
		code, result := s.apply(h[1], h[2], body[headerSize:])
		clear(body[headerSize:])
		if !s.event(code, result) || (code == ok && h[1] == lifecycle && h[2] == stopLink) {
			return
		}
	}
}

func (s *ipcSession) event(code byte, result []byte) bool {
	status := s.runtime.Status()
	var flags byte
	for i, on := range []bool{status.Ready, status.Bound, status.PeerReady, status.Mode == Full, s.available, s.stream != nil} {
		if on {
			flags |= 1 << i
		}
	}
	body := append(s.header[:], code, flags)
	body = append(body, result...)
	frame := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	frame = append(frame, body...)
	frame = append(frame, tag(s.key[:], 1, body)...)
	n, err := s.pipe.Write(frame)
	return err == nil && n == len(frame)
}

func (s *ipcSession) apply(capability, command byte, data []byte) (byte, []byte) {
	if s.borrowed != nil {
		return s.desktopRead(capability, command, data)
	}
	r := s.runtime
	switch capability {
	case serviceCapability:
		if command != 1 || !r.opts.IPC || r.opts.Mode == Headless {
			return unsupported, nil
		}
		return ok, s.serviceIPC(data)
	case enrollmentCapability:
		if command != 1 || len(data) == 0 || len(data) > 4096 || !r.opts.IPC || r.opts.Mode == Headless {
			return denied, nil
		}
		var q pairRequest
		if json.Unmarshal(data, &q) != nil {
			return invalid, nil
		}
		var result pairResult
		var err error
		switch {
		case q.Action == "open":
			s.withdraw()
			if r.currentNetwork() != nil {
				r.disable()
			}
			s.proposal = nil
			s.pairing, err = openEnrollment(r.opts, q.Key, q.Name)
			if err == nil {
				result.Local = s.pairing.id
			}
		case s.pairing == nil:
			return denied, nil
		default:
			result, err = s.link(q)
		}
		if err != nil {
			result = pairResult{Error: err.Error()}
		}
		payload, err := json.Marshal(result)
		if err != nil || len(payload) > 16384 {
			return invalid, nil
		}
		return ok, payload
	case lifecycle:
		if len(data) != 0 {
			return invalid, nil
		}
		switch command {
		case snapshot, stopLink: // snapshot, stop after acknowledgement
		case foregroundLink, backgroundLink:
			s.background = command == backgroundLink
			if s.background {
				s.withdraw()
			}
			if n := r.currentNetwork(); n != nil {
				n.setBackground(s.background)
			}
		case enableLink:
			if r.enable() != nil {
				return bindFailed, nil
			}
		case disableLink:
			s.withdraw()
			r.disable()
			s.pairing = nil
			s.proposal = nil
			s.stream = nil
		case promoteLink:
			r.promoteFull()
		default:
			return unsupported, nil
		}
	case provider:
		// A provider is present only when registered by Kotlin. Opening
		// a specific user-selected stream is the sole per-stream consent.
		if command != streamChunk && len(data) != 0 {
			return invalid, nil
		}
		switch command {
		case registerProvider:
			s.available = true
		case beginStream:
			if !s.available || s.stream != nil {
				return denied, nil
			}
			s.stream = sha256.New()
		case streamChunk:
			if s.stream == nil {
				return denied, nil
			}
			if len(data) == 0 {
				return invalid, nil
			}
			s.stream.Write(data)
		case finishStream:
			if s.stream == nil {
				return denied, nil
			}
			digest := s.stream.Sum(nil)
			s.stream = nil
			return ok, digest
		case cancelStream:
			s.stream = nil
		default:
			return unsupported, nil
		}
	default:
		return unsupported, nil
	}
	return ok, nil
}
